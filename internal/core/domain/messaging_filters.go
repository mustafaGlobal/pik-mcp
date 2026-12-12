package domain

import (
	"fmt"
	"strings"
)

// Conversation list filters ("Poruke" folders).
const (
	ConversationFilterInbox     = "inbox"
	ConversationFilterSaved     = "saved"
	ConversationFilterUnread    = "unread"
	ConversationFilterQuestions = "questions"
	ConversationFilterSearch    = "search"
)

// MaxConversationPage bounds conversation and Q&A inbox pages.
const MaxConversationPage = 10000

// MaxUnreadScanPages caps how many inbox pages the "unread" filter reads in
// one call; the result sets Truncated and NextPage when more remain.
const MaxUnreadScanPages = 10

// NormalizeConversationFilter validates a conversation filter; "" means inbox.
func NormalizeConversationFilter(filter string) (string, error) {
	switch f := strings.ToLower(strings.TrimSpace(filter)); f {
	case "", ConversationFilterInbox:
		return ConversationFilterInbox, nil
	case ConversationFilterSaved, ConversationFilterUnread, ConversationFilterQuestions:
		return f, nil
	default:
		return "", fmt.Errorf("invalid conversation filter %q: must be 'inbox', 'saved', 'unread', or 'questions'", filter)
	}
}

// ValidateConversationPage rejects pages outside 1..MaxConversationPage; 0 means 1.
func ValidateConversationPage(page int) (int, error) {
	if page == 0 {
		return 1, nil
	}
	if page < 0 || page > MaxConversationPage {
		return 0, fmt.Errorf("page must be between 1 and %d (got %d)", MaxConversationPage, page)
	}
	return page, nil
}

// IsUnread reports whether a conversation has unread messages.
func (c Conversation) IsUnread() bool {
	return !c.Seen || c.UnreadCount > 0
}

// InboxQuestion is one public question (pitanje) on one of the user's own
// listings, as shown in the Q&A inbox. Nullable values are pointers.
type InboxQuestion struct {
	ID            int    `json:"id"`
	ListingID     *int   `json:"listing_id"`
	ListingTitle  string `json:"listing_title,omitempty"`
	ListingURL    string `json:"listing_url,omitempty"`
	Question      string `json:"question"`
	AskerID       *int   `json:"asker_id"`
	AskerUsername string `json:"asker_username,omitempty"`
	ReplyCount    int    `json:"reply_count"`
	Answered      bool   `json:"answered"`
	CreatedAt     string `json:"created_at,omitempty"`
}

// ConversationSaveResult reports the outcome of saving or unsaving a
// conversation. Saved is the state read back from OLX.ba afterwards; nil
// means it could not be read back.
type ConversationSaveResult struct {
	ConversationID int    `json:"conversation_id"`
	Action         string `json:"action"`
	Saved          *bool  `json:"saved"`
	Changed        bool   `json:"changed"`
	Message        string `json:"message,omitempty"`
}
