package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// MessagesCmd groups direct messaging subcommands (`pik messages list|read|send|save|unsave`).
type MessagesCmd struct {
	List   MessagesListCmd   `cmd:"" aliases:"ls" default:"withargs" help:"List direct message conversations."`
	Read   MessagesReadCmd   `cmd:"" aliases:"show" help:"Read messages in a conversation thread."`
	Send   MessagesSendCmd   `cmd:"" help:"Send a direct message to a PIK user."`
	Save   MessagesSaveCmd   `cmd:"" help:"Save a conversation (Spasi razgovor)."`
	Unsave MessagesUnsaveCmd `cmd:"" help:"Remove a conversation from your saved conversations."`
}

// MessagesListCmd lists direct message conversations.
type MessagesListCmd struct {
	HTTPFlags `embed:""`
	Filter    string `name:"filter" default:"inbox" help:"Folder: inbox, saved, unread (scans up to 10 inbox pages), or questions (Q&A inbox)."`
	Saved     bool   `name:"saved" help:"Shortcut for --filter saved."`
	Query     string `name:"query" short:"q" help:"Search conversations by keyword (inbox and saved only)."`
	Page      int    `name:"page" default:"1" help:"Result page (1-based)."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
	JSONL     bool   `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one conversation per line)."`
}

func (c *MessagesListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	mg, ok := port.AsMessagingGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support direct messaging")
	}
	filter, err := domain.NormalizeConversationFilter(c.Filter)
	if err != nil {
		return err
	}
	if c.Saved {
		if filter != domain.ConversationFilterInbox && filter != domain.ConversationFilterSaved {
			return fmt.Errorf("--saved cannot be combined with --filter %s", filter)
		}
		filter = domain.ConversationFilterSaved
	}
	page, err := domain.ValidateConversationPage(c.Page)
	if err != nil {
		return err
	}
	list, err := mg.ListConversations(ctx, filter, c.Query, page)
	if err != nil {
		return err
	}
	if list.Filter == domain.ConversationFilterQuestions {
		return c.writeQuestions(out, list)
	}
	if c.JSONL {
		for _, conv := range list.Conversations {
			if err := writeJSONLine(out, conv); err != nil {
				return err
			}
		}
		return nil
	}
	if c.JSON {
		return writeJSONLine(out, list)
	}
	if list.Warning != "" {
		fmt.Fprintln(out, list.Warning)
	}
	if len(list.Conversations) == 0 {
		fmt.Fprintln(out, "No conversations found.")
		if list.Truncated {
			fmt.Fprintf(out, "Scanned %d inbox pages; continue with --page %d\n", list.ScannedPages, list.NextPage)
		}
		return nil
	}
	for _, conv := range list.Conversations {
		unread := ""
		if !conv.Seen || conv.UnreadCount > 0 {
			if conv.UnreadCount > 0 {
				unread = fmt.Sprintf(" [%d unread]", conv.UnreadCount)
			} else {
				unread = " [unread]"
			}
		}
		listingPart := ""
		if conv.Listing != nil && conv.Listing.Title != "" {
			listingPart = fmt.Sprintf(" · %s (#%d)", conv.Listing.Title, conv.Listing.ID)
		}
		ts := formatUnixShort(conv.UpdatedAt)
		fmt.Fprintf(out, "#%d  %s%s%s  (%s)\n", conv.ID, conv.Sender.Username, unread, listingPart, ts)
		if conv.LastMessage != nil && strings.TrimSpace(conv.LastMessage.Content) != "" {
			snippet := strings.ReplaceAll(strings.TrimSpace(conv.LastMessage.Content), "\n", " ")
			if len(snippet) > 120 {
				snippet = snippet[:117] + "..."
			}
			fmt.Fprintf(out, "    %s\n", snippet)
		}
	}
	if list.Truncated {
		fmt.Fprintf(out, "\nScanned %d inbox pages; continue with --page %d\n", list.ScannedPages, list.NextPage)
	} else if list.HasMore {
		fmt.Fprintf(out, "\nMore conversations available: pass --page %d\n", list.Page+1)
	}
	return nil
}

func (c *MessagesListCmd) writeQuestions(out io.Writer, list domain.ConversationList) error {
	if c.JSONL {
		return writeJSONLines(out, list.Questions)
	}
	if c.JSON {
		return writeJSONLine(out, list)
	}
	if list.Warning != "" {
		fmt.Fprintln(out, list.Warning)
	}
	if len(list.Questions) == 0 {
		fmt.Fprintln(out, "No questions found.")
		return nil
	}
	for _, q := range list.Questions {
		state := "unanswered"
		if q.Answered {
			state = fmt.Sprintf("%d replies", q.ReplyCount)
		}
		where := ""
		if q.ListingID != nil {
			where = fmt.Sprintf(" on #%d", *q.ListingID)
			if q.ListingTitle != "" {
				where += " " + q.ListingTitle
			}
		}
		who := q.AskerUsername
		if who == "" {
			who = "unknown"
		}
		fmt.Fprintf(out, "Q%d  %s%s  [%s]\n    %s\n", q.ID, who, where, state, q.Question)
	}
	if list.HasMore {
		fmt.Fprintf(out, "\nMore questions available: pass --page %d\n", list.Page+1)
	}
	return nil
}

// MessagesSaveCmd saves a conversation.
type MessagesSaveCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID to save."`
	JSON           bool `name:"json" help:"Emit JSON output."`
}

func (c *MessagesSaveCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	return runConversationSave(ctx, gateway, out, c.HTTPFlags, c.ConversationID, true, c.JSON)
}

// MessagesUnsaveCmd removes a conversation from the saved folder.
type MessagesUnsaveCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID to unsave."`
	JSON           bool `name:"json" help:"Emit JSON output."`
}

func (c *MessagesUnsaveCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	return runConversationSave(ctx, gateway, out, c.HTTPFlags, c.ConversationID, false, c.JSON)
}

func runConversationSave(ctx context.Context, gateway port.PikGateway, out io.Writer, flags HTTPFlags, id int, saved, asJSON bool) error {
	port.Configure(gateway, flags.options())
	sg, ok := port.AsConversationSaveGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support saving conversations")
	}
	if id <= 0 {
		return fmt.Errorf("conversation-id must be positive")
	}
	res, err := sg.SetConversationSaved(ctx, id, saved)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONLine(out, res)
	}
	fmt.Fprintf(out, "Conversation #%d: %s\n", res.ConversationID, res.Message)
	return nil
}

// MessagesReadCmd reads a conversation thread.
type MessagesReadCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID to read."`
	Page           int  `name:"page" default:"1" help:"Result page (1-based)."`
	MarkSeen       bool `name:"mark-seen" help:"Mark the conversation as read after fetching."`
	JSON           bool `name:"json" help:"Emit JSON output."`
	JSONL          bool `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one message per line)."`
}

func (c *MessagesReadCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	mg, ok := port.AsMessagingGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support direct messaging")
	}
	thread, err := mg.ListMessages(ctx, c.ConversationID, c.Page)
	if err != nil {
		return err
	}
	if c.MarkSeen {
		if err := mg.MarkConversationSeen(ctx, c.ConversationID); err != nil {
			return err
		}
	}
	if c.JSONL {
		for _, m := range thread.Messages {
			if err := writeJSONLine(out, m); err != nil {
				return err
			}
		}
		return nil
	}
	if c.JSON {
		return writeJSONLine(out, thread)
	}
	if len(thread.Messages) == 0 {
		fmt.Fprintf(out, "Conversation #%d has no messages on page %d.\n", thread.ConversationID, thread.Page)
		return nil
	}
	fmt.Fprintf(out, "Conversation #%d (page %d):\n", thread.ConversationID, thread.Page)
	// API returns newest-first; print oldest-first for natural reading.
	for i := len(thread.Messages) - 1; i >= 0; i-- {
		m := thread.Messages[i]
		sender := m.Sender.Username
		if sender == "" {
			sender = fmt.Sprintf("user#%d", m.SenderID)
		}
		fmt.Fprintf(out, "[%s] %s: %s\n", formatUnixShort(m.CreatedAt), sender, m.Content)
	}
	return nil
}

// MessagesSendCmd sends a direct message.
type MessagesSendCmd struct {
	HTTPFlags      `embed:""`
	To             string `name:"to" help:"Recipient PIK username."`
	ToID           int    `name:"to-id" help:"Recipient PIK user ID."`
	Listing        string `name:"listing" help:"Optional listing ID or OLX URL to reference."`
	ConversationID int    `name:"conversation" help:"Optional existing conversation ID."`
	Message        string `name:"message" short:"m" required:"" help:"Message text to send."`
	JSON           bool   `name:"json" help:"Emit JSON output."`
}

func (c *MessagesSendCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	mg, ok := port.AsMessagingGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support direct messaging")
	}
	var listingID int
	if strings.TrimSpace(c.Listing) != "" {
		id, err := domain.ParseListingID(c.Listing)
		if err != nil {
			return fmt.Errorf("invalid --listing %q: %w", c.Listing, err)
		}
		listingID = id
	}
	msg, err := mg.SendMessage(ctx, domain.SendMessageInput{
		ReceiverID:       c.ToID,
		ReceiverUsername: c.To,
		Content:          c.Message,
		ListingID:        listingID,
		ConversationID:   c.ConversationID,
	})
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, msg)
	}
	fmt.Fprintf(out, "Sent message #%d (%s)\n", msg.ID, formatUnixShort(msg.CreatedAt))
	return nil
}

// QuestionsCmd groups public listing Q&A (`pitanja`) subcommands.
type QuestionsCmd struct {
	List  QuestionsListCmd  `cmd:"" aliases:"ls" help:"List public questions and answers on a listing."`
	Ask   QuestionsAskCmd   `cmd:"" help:"Post a public question on a listing."`
	Reply QuestionsReplyCmd `cmd:"" help:"Reply to a public question on your own listing."`
}

// QuestionsListCmd lists public questions on a listing.
type QuestionsListCmd struct {
	HTTPFlags `embed:""`
	Listing   string `arg:"" name:"listing" help:"Listing ID or OLX URL."`
	Page      int    `name:"page" default:"1" help:"Result page (1-based)."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
	JSONL     bool   `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one question per line)."`
}

func (c *QuestionsListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	qg, ok := port.AsQAGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support listing questions")
	}
	listingID, err := domain.ParseListingID(c.Listing)
	if err != nil {
		return err
	}
	res, err := qg.ListListingQuestions(ctx, listingID, c.Page)
	if err != nil {
		return err
	}
	if c.JSONL {
		for _, q := range res.Questions {
			if err := writeJSONLine(out, q); err != nil {
				return err
			}
		}
		return nil
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if len(res.Questions) == 0 {
		fmt.Fprintf(out, "Listing #%d has no public questions.\n", listingID)
		return nil
	}
	fmt.Fprintf(out, "Questions for listing #%d (page %d/%d, total %d):\n", listingID, res.Page, res.LastPage, res.Total)
	for _, q := range res.Questions {
		fmt.Fprintf(out, "Q#%d [%s] %s: %s\n", q.ID, formatUnixShort(q.CreatedAt), q.User.Username, strings.TrimSpace(q.Question))
		for _, r := range q.Replies {
			fmt.Fprintf(out, "  ↳ A#%d [%s] %s: %s\n", r.ID, formatUnixShort(r.CreatedAt), r.User.Username, strings.TrimSpace(r.Question))
		}
	}
	return nil
}

// QuestionsAskCmd posts a new public question on a listing.
type QuestionsAskCmd struct {
	HTTPFlags `embed:""`
	Listing   string `arg:"" name:"listing" help:"Listing ID or OLX URL."`
	Question  string `arg:"" name:"question" help:"Public question text."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
}

func (c *QuestionsAskCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	qg, ok := port.AsQAGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support listing questions")
	}
	listingID, err := domain.ParseListingID(c.Listing)
	if err != nil {
		return err
	}
	q, err := qg.PostListingQuestion(ctx, domain.PostQuestionInput{
		ListingID: listingID,
		Question:  c.Question,
	})
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, q)
	}
	fmt.Fprintf(out, "Posted question #%d on listing #%d\n", q.ID, listingID)
	return nil
}

// QuestionsReplyCmd posts a seller reply to an existing public question.
type QuestionsReplyCmd struct {
	HTTPFlags  `embed:""`
	Listing    string `arg:"" name:"listing" help:"Listing ID or OLX URL."`
	QuestionID int    `arg:"" name:"question-id" help:"Parent question ID to reply to."`
	Reply      string `arg:"" name:"reply" help:"Reply text."`
	JSON       bool   `name:"json" help:"Emit JSON output."`
}

func (c *QuestionsReplyCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	qg, ok := port.AsQAGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support listing questions")
	}
	listingID, err := domain.ParseListingID(c.Listing)
	if err != nil {
		return err
	}
	if c.QuestionID <= 0 {
		return fmt.Errorf("question-id must be positive")
	}
	q, err := qg.PostListingQuestion(ctx, domain.PostQuestionInput{
		ListingID: listingID,
		Question:  c.Reply,
		ParentID:  c.QuestionID,
	})
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, q)
	}
	fmt.Fprintf(out, "Posted reply #%d to question #%d on listing #%d\n", q.ID, c.QuestionID, listingID)
	return nil
}

func formatUnixShort(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04")
}
