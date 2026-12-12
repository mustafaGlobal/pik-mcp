package pik

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

const (
	defaultConversationsPageSize = 15
	defaultMessagesPageSize      = 20
)

type participantDTO struct {
	ID              int    `json:"id"`
	Type            string `json:"type"`
	Username        string `json:"username"`
	Avatar          string `json:"avatar"`
	AvgResponseTime *int   `json:"avg_response_time"`
	FastResponse    bool   `json:"fast_response"`
}

func (p participantDTO) toDomain() domain.MessageParticipant {
	return domain.MessageParticipant{
		ID:              p.ID,
		Type:            p.Type,
		Username:        p.Username,
		Avatar:          p.Avatar,
		AvgResponseTime: p.AvgResponseTime,
		FastResponse:    p.FastResponse,
	}
}

type conversationListingDTO struct {
	ID           int      `json:"id"`
	Title        string   `json:"title"`
	Slug         string   `json:"slug"`
	DisplayPrice string   `json:"display_price"`
	Price        *float64 `json:"price"`
	UserID       int      `json:"user_id"`
	Status       string   `json:"status"`
}

func (l *conversationListingDTO) toDomain() *domain.ConversationListing {
	if l == nil || l.ID <= 0 {
		return nil
	}
	u := ""
	if l.Slug != "" {
		u = "https://olx.ba/artikal/" + l.Slug
	} else {
		u = fmt.Sprintf("https://olx.ba/artikal/%d", l.ID)
	}
	return &domain.ConversationListing{
		ID:           l.ID,
		Title:        l.Title,
		Slug:         l.Slug,
		DisplayPrice: l.DisplayPrice,
		Price:        l.Price,
		UserID:       l.UserID,
		Status:       l.Status,
		URL:          u,
	}
}

type messagePreviewDTO struct {
	ID      int    `json:"id"`
	Type    string `json:"type"`
	Content string `json:"content"`
}

type conversationDTO struct {
	ID             int                     `json:"id"`
	Seen           bool                    `json:"seen"`
	Saved          bool                    `json:"saved"`
	UnreadMessages int                     `json:"unread_messages"`
	Sender         participantDTO          `json:"sender"`
	LastMessage    *messagePreviewDTO      `json:"last_message"`
	Listing        *conversationListingDTO `json:"listing"`
	CreatedAt      int64                   `json:"created_at"`
	UpdatedAt      int64                   `json:"updated_at"`
}

type conversationsResponseDTO struct {
	Data []conversationDTO `json:"data"`
	Meta *struct {
		CurrentPage int `json:"current_page"`
		LastPage    int `json:"last_page"`
	} `json:"meta"`
}

type directMessageDTO struct {
	ID        int            `json:"id"`
	Type      string         `json:"type"`
	Status    string         `json:"status"`
	Content   string         `json:"content"`
	Sender    participantDTO `json:"sender"`
	SenderID  int            `json:"sender_id"`
	CreatedAt int64          `json:"created_at"`
}

func (m directMessageDTO) toDomain(conversationID int) domain.DirectMessage {
	senderID := m.SenderID
	if senderID == 0 {
		senderID = m.Sender.ID
	}
	return domain.DirectMessage{
		ID:             m.ID,
		ConversationID: conversationID,
		Type:           m.Type,
		Status:         m.Status,
		Content:        m.Content,
		Sender:         m.Sender.toDomain(),
		SenderID:       senderID,
		CreatedAt:      m.CreatedAt,
	}
}

type messagesResponseDTO struct {
	Data []directMessageDTO `json:"data"`
	Meta struct {
		Saved       bool `json:"saved"`
		CurrentPage int  `json:"current_page"`
		LastPage    int  `json:"last_page"`
	} `json:"meta"`
}

type questionDTO struct {
	ID        int            `json:"id"`
	Question  string         `json:"question"`
	User      participantDTO `json:"user"`
	Reply     []questionDTO  `json:"reply"`
	CreatedAt int64          `json:"created_at"`
	UpdatedAt *int64         `json:"updated_at"`
}

func (q questionDTO) toDomain(listingID int) domain.ListingQuestion {
	var replies []domain.ListingQuestionReply
	if len(q.Reply) > 0 {
		replies = make([]domain.ListingQuestionReply, 0, len(q.Reply))
		for _, r := range q.Reply {
			replies = append(replies, domain.ListingQuestionReply{
				ID:        r.ID,
				ListingID: listingID,
				Question:  r.Question,
				User:      r.User.toDomain(),
				CreatedAt: r.CreatedAt,
				UpdatedAt: r.UpdatedAt,
			})
		}
	}
	return domain.ListingQuestion{
		ID:        q.ID,
		ListingID: listingID,
		Question:  q.Question,
		User:      q.User.toDomain(),
		Replies:   replies,
		CreatedAt: q.CreatedAt,
		UpdatedAt: q.UpdatedAt,
	}
}

type questionsResponseDTO struct {
	Data []questionDTO `json:"data"`
	Meta struct {
		CurrentPage int `json:"current_page"`
		LastPage    int `json:"last_page"`
		PerPage     int `json:"per_page"`
		Total       int `json:"total"`
	} `json:"meta"`
}

// ListConversations implements port.PikMessagingGateway.
//
// Filters: "inbox" (GET /conversations), "saved" (GET /conversations/saved),
// "unread" (client-side filter over inbox pages; OLX.ba has no unread list
// route: GET /conversations/unread answers 405 "Supported methods: DELETE",
// i.e. it is the delete-conversation route) and "questions" (the Q&A inbox,
// GET /user/questions, see listInboxQuestions). A non-empty query searches
// via GET /conversations/search?q=.
func (c *Client) ListConversations(ctx context.Context, filter string, query string, page int) (domain.ConversationList, error) {
	page, err := domain.ValidateConversationPage(page)
	if err != nil {
		return domain.ConversationList{}, err
	}
	query = strings.TrimSpace(query)
	filter, err = domain.NormalizeConversationFilter(filter)
	if err != nil {
		return domain.ConversationList{}, err
	}

	switch {
	case query != "":
		if filter == domain.ConversationFilterUnread || filter == domain.ConversationFilterQuestions {
			return domain.ConversationList{}, fmt.Errorf("query cannot be combined with filter %q", filter)
		}
		v := url.Values{
			"q":    {query},
			"page": {strconv.Itoa(page)},
		}
		return c.conversationsPage(ctx, c.baseURL()+"/conversations/search?"+v.Encode(), domain.ConversationFilterSearch, query, page)
	case filter == domain.ConversationFilterSaved:
		return c.conversationsPage(ctx, fmt.Sprintf("%s/conversations/saved?page=%d", c.baseURL(), page), filter, "", page)
	case filter == domain.ConversationFilterUnread:
		return c.unreadConversations(ctx, page)
	case filter == domain.ConversationFilterQuestions:
		return c.listInboxQuestions(ctx, page)
	default:
		return c.conversationsPage(ctx, fmt.Sprintf("%s/conversations?page=%d", c.baseURL(), page), filter, "", page)
	}
}

func (c *Client) conversationsPage(ctx context.Context, endpoint, filter, query string, page int) (domain.ConversationList, error) {
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.ConversationList{}, err
	}

	var resp conversationsResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		return domain.ConversationList{}, fmt.Errorf("error decoding conversations JSON: %w", err)
	}

	convs := make([]domain.Conversation, 0, len(resp.Data))
	for _, item := range resp.Data {
		var preview *domain.MessagePreview
		if item.LastMessage != nil {
			preview = &domain.MessagePreview{
				ID:      item.LastMessage.ID,
				Type:    item.LastMessage.Type,
				Content: item.LastMessage.Content,
			}
		}
		convs = append(convs, domain.Conversation{
			ID:          item.ID,
			Seen:        item.Seen,
			Saved:       item.Saved,
			UnreadCount: item.UnreadMessages,
			Sender:      item.Sender.toDomain(),
			LastMessage: preview,
			Listing:     item.Listing.toDomain(),
			CreatedAt:   item.CreatedAt,
			UpdatedAt:   item.UpdatedAt,
		})
	}

	hasMore := len(convs) >= defaultConversationsPageSize
	if resp.Meta != nil && resp.Meta.LastPage > 0 {
		hasMore = resp.Meta.CurrentPage < resp.Meta.LastPage
	}

	return domain.ConversationList{
		Conversations: convs,
		Filter:        filter,
		Query:         query,
		Page:          page,
		HasMore:       hasMore,
	}, nil
}

// unreadConversations scans up to MaxUnreadScanPages inbox pages starting at
// page and keeps the unread ones (unseen, or unread_messages > 0). When more
// inbox pages remain it sets Truncated, HasMore and NextPage (the inbox page
// to continue from).
func (c *Client) unreadConversations(ctx context.Context, page int) (domain.ConversationList, error) {
	result := domain.ConversationList{
		Conversations: []domain.Conversation{},
		Filter:        domain.ConversationFilterUnread,
		Page:          page,
	}
	current := page
	for scanned := 0; scanned < domain.MaxUnreadScanPages; scanned++ {
		inbox, err := c.conversationsPage(ctx, fmt.Sprintf("%s/conversations?page=%d", c.baseURL(), current), domain.ConversationFilterInbox, "", current)
		if err != nil {
			return domain.ConversationList{}, err
		}
		result.ScannedPages++
		for _, conv := range inbox.Conversations {
			if conv.IsUnread() {
				result.Conversations = append(result.Conversations, conv)
			}
		}
		if !inbox.HasMore || len(inbox.Conversations) == 0 {
			return result, nil
		}
		if current >= domain.MaxConversationPage {
			return result, nil
		}
		current++
	}
	result.HasMore = true
	result.Truncated = true
	result.NextPage = current
	return result, nil
}

// ListMessages implements port.PikMessagingGateway.
func (c *Client) ListMessages(ctx context.Context, conversationID int, page int) (domain.MessageThread, error) {
	if conversationID <= 0 {
		return domain.MessageThread{}, fmt.Errorf("conversation_id must be positive")
	}
	if page <= 0 {
		page = 1
	}

	endpoint := fmt.Sprintf("%s/conversations/%d/messages?page=%d", c.baseURL(), conversationID, page)
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.MessageThread{}, err
	}

	var resp messagesResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		return domain.MessageThread{}, fmt.Errorf("error decoding messages JSON: %w", err)
	}

	msgs := make([]domain.DirectMessage, 0, len(resp.Data))
	for _, m := range resp.Data {
		msgs = append(msgs, m.toDomain(conversationID))
	}

	hasMore := len(msgs) >= defaultMessagesPageSize
	if resp.Meta.LastPage > 0 {
		hasMore = resp.Meta.CurrentPage < resp.Meta.LastPage
	}

	return domain.MessageThread{
		ConversationID: conversationID,
		Messages:       msgs,
		Saved:          resp.Meta.Saved,
		Page:           page,
		HasMore:        hasMore,
	}, nil
}

// SendMessage implements port.PikMessagingGateway.
func (c *Client) SendMessage(ctx context.Context, input domain.SendMessageInput) (domain.DirectMessage, error) {
	if err := input.Validate(); err != nil {
		return domain.DirectMessage{}, err
	}

	reqBody := map[string]any{
		"content": input.Content,
	}
	if input.ReceiverID > 0 {
		reqBody["receiver_id"] = input.ReceiverID
	}
	if u := strings.TrimSpace(input.ReceiverUsername); u != "" {
		reqBody["receiver_username"] = u
	}
	if input.ListingID > 0 {
		reqBody["listing_id"] = input.ListingID
	}
	if input.ConversationID > 0 {
		reqBody["conversation_id"] = input.ConversationID
	}
	if t := strings.TrimSpace(input.Type); t != "" {
		reqBody["type"] = t
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return domain.DirectMessage{}, fmt.Errorf("encode send message payload: %w", err)
	}

	body, err := c.doAuthed(ctx, http.MethodPost, c.baseURL()+"/message", payload, true, true)
	if err != nil {
		return domain.DirectMessage{}, err
	}

	trimmed := bytes.TrimSpace(body)
	var wrapped struct {
		Data *directMessageDTO `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &wrapped); err == nil && wrapped.Data != nil && (wrapped.Data.ID > 0 || wrapped.Data.Content != "") {
		return wrapped.Data.toDomain(input.ConversationID), nil
	}

	var dto directMessageDTO
	if err := json.Unmarshal(trimmed, &dto); err != nil {
		return domain.DirectMessage{}, fmt.Errorf("error decoding send message JSON: %w", err)
	}
	return dto.toDomain(input.ConversationID), nil
}

// MarkConversationSeen implements port.PikMessagingGateway.
func (c *Client) MarkConversationSeen(ctx context.Context, conversationID int) error {
	if conversationID <= 0 {
		return fmt.Errorf("conversation_id must be positive")
	}
	endpoint := fmt.Sprintf("%s/conversations/%d/seen", c.baseURL(), conversationID)
	_, err := c.doAuthed(ctx, http.MethodPost, endpoint, []byte("{}"), true, true)
	return err
}

// ListListingQuestions implements port.PikQAGateway.
func (c *Client) ListListingQuestions(ctx context.Context, listingID int, page int) (domain.ListingQuestionsPage, error) {
	if listingID <= 0 {
		return domain.ListingQuestionsPage{}, fmt.Errorf("listing_id must be positive")
	}
	if page <= 0 {
		page = 1
	}

	endpoint := fmt.Sprintf("%s/listings/%d/questions?page=%d", c.baseURL(), listingID, page)
	body, err := c.doWithRetries(ctx, http.MethodGet, endpoint, nil, resolvedCreds{})
	if err != nil {
		return domain.ListingQuestionsPage{}, err
	}

	var resp questionsResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		return domain.ListingQuestionsPage{}, fmt.Errorf("error decoding listing questions JSON: %w", err)
	}

	questions := make([]domain.ListingQuestion, 0, len(resp.Data))
	for _, q := range resp.Data {
		questions = append(questions, q.toDomain(listingID))
	}

	currentPage := resp.Meta.CurrentPage
	if currentPage <= 0 {
		currentPage = page
	}
	lastPage := resp.Meta.LastPage
	if lastPage <= 0 {
		lastPage = currentPage
	}

	return domain.ListingQuestionsPage{
		ListingID: listingID,
		Questions: questions,
		Page:      currentPage,
		LastPage:  lastPage,
		PerPage:   resp.Meta.PerPage,
		Total:     resp.Meta.Total,
	}, nil
}

// PostListingQuestion implements port.PikQAGateway.
func (c *Client) PostListingQuestion(ctx context.Context, input domain.PostQuestionInput) (domain.ListingQuestion, error) {
	if err := input.Validate(); err != nil {
		return domain.ListingQuestion{}, err
	}

	reqBody := map[string]any{
		"question": input.Question,
	}
	if input.ParentID > 0 {
		reqBody["parent_id"] = input.ParentID
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return domain.ListingQuestion{}, fmt.Errorf("encode question payload: %w", err)
	}

	endpoint := fmt.Sprintf("%s/listings/%d/questions", c.baseURL(), input.ListingID)
	body, err := c.doAuthed(ctx, http.MethodPost, endpoint, payload, true, true)
	if err != nil {
		return domain.ListingQuestion{}, err
	}

	trimmed := bytes.TrimSpace(body)
	var wrapped struct {
		Data *questionDTO `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &wrapped); err == nil && wrapped.Data != nil && (wrapped.Data.ID > 0 || wrapped.Data.Question != "") {
		return wrapped.Data.toDomain(input.ListingID), nil
	}

	var dto questionDTO
	if err := json.Unmarshal(trimmed, &dto); err != nil {
		return domain.ListingQuestion{}, fmt.Errorf("error decoding post question JSON: %w", err)
	}
	if dto.Question == "" {
		dto.Question = input.Question
	}
	return dto.toDomain(input.ListingID), nil
}
