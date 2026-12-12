package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type listConversationsArgs struct {
	Filter string `json:"filter,omitempty" jsonschema:"conversation folder: 'inbox' (default), 'saved', 'unread' (unread conversations found in up to 10 inbox pages from page), or 'questions' (Q&A inbox: public questions on your listings)"`
	Query  string `json:"query,omitempty" jsonschema:"optional search keyword to filter conversations via GET /conversations/search"`
	Page   int    `json:"page,omitempty" jsonschema:"result page, 1-based (default 1)"`
}

type readConversationArgs struct {
	ConversationID int `json:"conversation_id" jsonschema:"conversation ID from list_conversations"`
	Page           int `json:"page,omitempty" jsonschema:"result page, 1-based (default 1)"`
}

type sendMessageArgs struct {
	ReceiverID       int    `json:"receiver_id,omitempty" jsonschema:"recipient PIK user ID (required if receiver_username is omitted)"`
	ReceiverUsername string `json:"receiver_username,omitempty" jsonschema:"recipient PIK username (required if receiver_id is omitted)"`
	Content          string `json:"content" jsonschema:"direct message text to send"`
	ListingID        int    `json:"listing_id,omitempty" jsonschema:"optional listing ID to reference when messaging a seller about an ad"`
	ConversationID   int    `json:"conversation_id,omitempty" jsonschema:"optional existing conversation ID"`
}

type markConversationSeenArgs struct {
	ConversationID int `json:"conversation_id" jsonschema:"conversation ID to mark as read"`
}

type markConversationSeenResult struct {
	ConversationID int  `json:"conversation_id"`
	Seen           bool `json:"seen"`
}

type listListingQuestionsArgs struct {
	ListingID int `json:"listing_id" jsonschema:"listing ID to fetch public questions and answers for"`
	Page      int `json:"page,omitempty" jsonschema:"result page, 1-based (default 1)"`
}

type askListingQuestionArgs struct {
	ListingID int    `json:"listing_id" jsonschema:"listing ID to post a public question on"`
	Question  string `json:"question" jsonschema:"public question text"`
}

type replyListingQuestionArgs struct {
	ListingID  int    `json:"listing_id" jsonschema:"listing ID that you own"`
	QuestionID int    `json:"question_id" jsonschema:"parent question ID to reply to"`
	Reply      string `json:"reply" jsonschema:"public reply text"`
}

func registerMessagingReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "list_conversations",
		Title: "List PIK direct message conversations",
		Description: "List authenticated buyer-seller direct message conversations from your PIK inbox, saved folder, or search query. " +
			"filter='unread' reads up to 10 inbox pages per call (one request each) and returns only unread conversations; when more remain it sets truncated=true and next_page to pass as page. " +
			"filter='questions' returns the Q&A inbox in questions[] (public questions on your listings, with answered/reply_count) and conversations=[]. " +
			"query cannot be combined with 'unread' or 'questions'. page is 1..10000.",
		Annotations: readOnlyAnnotations("List PIK direct message conversations"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listConversationsArgs) (*mcpsdk.CallToolResult, domain.ConversationList, error) {
		mg, ok := port.AsMessagingGateway(gateway)
		if !ok {
			return nil, domain.ConversationList{}, fmt.Errorf("gateway does not support direct messaging")
		}
		filter, err := domain.NormalizeConversationFilter(in.Filter)
		if err != nil {
			return nil, domain.ConversationList{}, err
		}
		page, err := domain.ValidateConversationPage(in.Page)
		if err != nil {
			return nil, domain.ConversationList{}, err
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.ConversationList, error) {
			return mg.ListConversations(c, filter, in.Query, page)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "read_conversation",
		Title:       "Read PIK conversation messages",
		Description: "Read messages in an authenticated PIK direct message conversation thread by conversation_id.",
		Annotations: readOnlyAnnotations("Read PIK conversation messages"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in readConversationArgs) (*mcpsdk.CallToolResult, domain.MessageThread, error) {
		mg, ok := port.AsMessagingGateway(gateway)
		if !ok {
			return nil, domain.MessageThread{}, fmt.Errorf("gateway does not support direct messaging")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.MessageThread, error) {
			return mg.ListMessages(c, in.ConversationID, in.Page)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_listing_questions",
		Title:       "List public listing questions (pitanja)",
		Description: "Fetch public questions and seller replies (pitanja) on an OLX.ba / PIK listing.",
		Annotations: readOnlyAnnotations("List public listing questions"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in listListingQuestionsArgs) (*mcpsdk.CallToolResult, domain.ListingQuestionsPage, error) {
		qg, ok := port.AsQAGateway(gateway)
		if !ok {
			return nil, domain.ListingQuestionsPage{}, fmt.Errorf("gateway does not support listing questions")
		}
		res, err := qg.ListListingQuestions(ctx, in.ListingID, in.Page)
		if err != nil {
			return nil, domain.ListingQuestionsPage{}, formatToolError(err)
		}
		return nil, res, nil
	})
}

func registerMessagingWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "send_message",
		Title:       "Send a PIK direct message",
		Description: "Send a direct message to a PIK user (by receiver_username or receiver_id), optionally linked to a listing_id or existing conversation_id. Requires --enable-writes and OAuth write scope.",
		Annotations: writeOnceAnnotations("Send a PIK direct message"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in sendMessageArgs) (*mcpsdk.CallToolResult, domain.DirectMessage, error) {
		mg, ok := port.AsMessagingGateway(gateway)
		if !ok {
			return nil, domain.DirectMessage{}, fmt.Errorf("gateway does not support direct messaging")
		}
		payload := domain.SendMessageInput{
			ReceiverID:       in.ReceiverID,
			ReceiverUsername: in.ReceiverUsername,
			Content:          in.Content,
			ListingID:        in.ListingID,
			ConversationID:   in.ConversationID,
		}
		return runWriteTool(ctx, gateway, req, "send_message", in.ListingID, func(*writeAuditMeta) error {
			return payload.Validate()
		}, func(c context.Context, _ *writeAuditMeta) (domain.DirectMessage, error) {
			return mg.SendMessage(c, payload)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "mark_conversation_seen",
		Title:       "Mark a PIK conversation as seen",
		Description: "Mark a direct message conversation as read via POST /conversations/:id/seen. Requires --enable-writes and OAuth write scope.",
		Annotations: writeIdempotentAnnotations("Mark a PIK conversation as seen"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in markConversationSeenArgs) (*mcpsdk.CallToolResult, markConversationSeenResult, error) {
		mg, ok := port.AsMessagingGateway(gateway)
		if !ok {
			return nil, markConversationSeenResult{}, fmt.Errorf("gateway does not support direct messaging")
		}
		return runWriteTool(ctx, gateway, req, "mark_conversation_seen", 0, func(*writeAuditMeta) error {
			if in.ConversationID <= 0 {
				return fmt.Errorf("conversation_id must be positive")
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (markConversationSeenResult, error) {
			if err := mg.MarkConversationSeen(c, in.ConversationID); err != nil {
				return markConversationSeenResult{}, err
			}
			return markConversationSeenResult{ConversationID: in.ConversationID, Seen: true}, nil
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "ask_listing_question",
		Title:       "Post a public question on a listing",
		Description: "Post a new public question (pitanje) on an OLX.ba / PIK listing. Requires --enable-writes and OAuth write scope.",
		Annotations: writeOnceAnnotations("Post a public question on a listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in askListingQuestionArgs) (*mcpsdk.CallToolResult, domain.ListingQuestion, error) {
		qg, ok := port.AsQAGateway(gateway)
		if !ok {
			return nil, domain.ListingQuestion{}, fmt.Errorf("gateway does not support listing questions")
		}
		payload := domain.PostQuestionInput{
			ListingID: in.ListingID,
			Question:  in.Question,
		}
		return runWriteTool(ctx, gateway, req, "ask_listing_question", in.ListingID, func(*writeAuditMeta) error {
			return payload.Validate()
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingQuestion, error) {
			return qg.PostListingQuestion(c, payload)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "reply_listing_question",
		Title:       "Reply to a public question on your listing",
		Description: "Post a seller reply to an existing public question on your own listing. Requires --enable-writes and OAuth write scope.",
		Annotations: writeOnceAnnotations("Reply to a public question on your listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in replyListingQuestionArgs) (*mcpsdk.CallToolResult, domain.ListingQuestion, error) {
		qg, ok := port.AsQAGateway(gateway)
		if !ok {
			return nil, domain.ListingQuestion{}, fmt.Errorf("gateway does not support listing questions")
		}
		payload := domain.PostQuestionInput{
			ListingID: in.ListingID,
			Question:  in.Reply,
			ParentID:  in.QuestionID,
		}
		return runWriteTool(ctx, gateway, req, "reply_listing_question", in.ListingID, func(*writeAuditMeta) error {
			if in.QuestionID <= 0 {
				return fmt.Errorf("question_id must be positive")
			}
			return payload.Validate()
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingQuestion, error) {
			return qg.PostListingQuestion(c, payload)
		})
	})
}
