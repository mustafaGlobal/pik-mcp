package domain

import (
	"fmt"
	"strings"
)

// MessageParticipant represents a user participating in a direct message
// conversation or a public listing Q&A thread.
type MessageParticipant struct {
	ID              int    `json:"id"`
	Type            string `json:"type,omitempty"`
	Username        string `json:"username"`
	Avatar          string `json:"avatar,omitempty"`
	AvgResponseTime *int   `json:"avg_response_time,omitempty"`
	FastResponse    bool   `json:"fast_response,omitempty"`
}

// ConversationListing summarizes the listing attached to a buyer-seller
// conversation, when present.
type ConversationListing struct {
	ID           int      `json:"id"`
	Title        string   `json:"title"`
	Slug         string   `json:"slug,omitempty"`
	DisplayPrice string   `json:"display_price,omitempty"`
	Price        *float64 `json:"price,omitempty"`
	UserID       int      `json:"user_id,omitempty"`
	Status       string   `json:"status,omitempty"`
	URL          string   `json:"url,omitempty"`
}

// MessagePreview holds the latest message snippet shown in a conversation list.
type MessagePreview struct {
	ID      int    `json:"id"`
	Type    string `json:"type,omitempty"`
	Content string `json:"content"`
}

// Conversation represents one buyer-seller (or private) message thread in the
// authenticated user's inbox.
type Conversation struct {
	ID          int                  `json:"id"`
	Seen        bool                 `json:"seen"`
	Saved       bool                 `json:"saved"`
	UnreadCount int                  `json:"unread_messages"`
	Sender      MessageParticipant   `json:"sender"`
	LastMessage *MessagePreview      `json:"last_message,omitempty"`
	Listing     *ConversationListing `json:"listing,omitempty"`
	CreatedAt   int64                `json:"created_at,omitempty"`
	UpdatedAt   int64                `json:"updated_at,omitempty"`
}

// ConversationList is one page of direct message conversations.
//
// Questions is only set by the "questions" filter (the Q&A inbox), and
// Truncated/NextPage only by the "unread" filter, which scans inbox pages.
type ConversationList struct {
	Conversations []Conversation  `json:"conversations"`
	Questions     []InboxQuestion `json:"questions,omitempty"`
	Filter        string          `json:"filter,omitempty"`
	Query         string          `json:"query,omitempty"`
	Page          int             `json:"page"`
	HasMore       bool            `json:"has_more"`
	NextPage      int             `json:"next_page,omitempty"`
	ScannedPages  int             `json:"scanned_pages,omitempty"`
	Truncated     bool            `json:"truncated,omitempty"`
	Warning       string          `json:"warning,omitempty"`
}

// DirectMessage represents a single message inside a conversation thread.
type DirectMessage struct {
	ID             int                `json:"id"`
	ConversationID int                `json:"conversation_id,omitempty"`
	Type           string             `json:"type,omitempty"`
	Status         string             `json:"status,omitempty"`
	Content        string             `json:"content"`
	Sender         MessageParticipant `json:"sender"`
	SenderID       int                `json:"sender_id,omitempty"`
	CreatedAt      int64              `json:"created_at,omitempty"`
}

// MessageThread is one page of messages belonging to a conversation.
type MessageThread struct {
	ConversationID int             `json:"conversation_id"`
	Messages       []DirectMessage `json:"messages"`
	Saved          bool            `json:"saved"`
	Page           int             `json:"page"`
	HasMore        bool            `json:"has_more"`
}

// SendMessageInput is the validated payload for POST /message.
type SendMessageInput struct {
	ReceiverID       int    `json:"receiver_id,omitempty"`
	ReceiverUsername string `json:"receiver_username,omitempty"`
	Content          string `json:"content"`
	ListingID        int    `json:"listing_id,omitempty"`
	ConversationID   int    `json:"conversation_id,omitempty"`
	Type             string `json:"type,omitempty"`
}

// Validate ensures the send-message payload has a recipient and non-empty content.
func (in SendMessageInput) Validate() error {
	if in.ReceiverID <= 0 && strings.TrimSpace(in.ReceiverUsername) == "" {
		return fmt.Errorf("either receiver_id or receiver_username is required")
	}
	if strings.TrimSpace(in.Content) == "" {
		return fmt.Errorf("message content is required")
	}
	if in.ListingID < 0 {
		return fmt.Errorf("listing_id must be non-negative")
	}
	if in.ConversationID < 0 {
		return fmt.Errorf("conversation_id must be non-negative")
	}
	return nil
}

// ListingQuestionReply represents a seller reply to a public listing question.
type ListingQuestionReply struct {
	ID        int                `json:"id"`
	ListingID int                `json:"listing_id,omitempty"`
	Question  string             `json:"question"`
	User      MessageParticipant `json:"user"`
	CreatedAt int64              `json:"created_at,omitempty"`
	UpdatedAt *int64             `json:"updated_at,omitempty"`
}

// ListingQuestion represents a public question (and its seller replies) on a listing.
type ListingQuestion struct {
	ID        int                    `json:"id"`
	ListingID int                    `json:"listing_id,omitempty"`
	Question  string                 `json:"question"`
	User      MessageParticipant     `json:"user"`
	Replies   []ListingQuestionReply `json:"replies,omitempty"`
	CreatedAt int64                  `json:"created_at,omitempty"`
	UpdatedAt *int64                 `json:"updated_at,omitempty"`
}

// ListingQuestionsPage is one paginated page of public listing questions.
type ListingQuestionsPage struct {
	ListingID int               `json:"listing_id"`
	Questions []ListingQuestion `json:"questions"`
	Page      int               `json:"page"`
	LastPage  int               `json:"last_page"`
	PerPage   int               `json:"per_page"`
	Total     int               `json:"total"`
}

// PostQuestionInput is the validated payload for POST /listings/:id/questions.
// When ParentID > 0, the request posts a seller reply to an existing question.
type PostQuestionInput struct {
	ListingID int    `json:"listing_id"`
	Question  string `json:"question"`
	ParentID  int    `json:"parent_id,omitempty"`
}

// Validate ensures the listing ID and question/reply text are valid.
func (in PostQuestionInput) Validate() error {
	if in.ListingID <= 0 {
		return fmt.Errorf("listing_id must be positive")
	}
	if strings.TrimSpace(in.Question) == "" {
		if in.ParentID > 0 {
			return fmt.Errorf("reply text is required")
		}
		return fmt.Errorf("question text is required")
	}
	if in.ParentID < 0 {
		return fmt.Errorf("parent_id must be non-negative")
	}
	return nil
}
