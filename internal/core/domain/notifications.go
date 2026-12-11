package domain

import (
	"fmt"
	"regexp"
	"strings"
)

// Notification is one OLX.ba account notification (obavještenje).
type Notification struct {
	ID        string `json:"id"`
	Category  string `json:"category"` // raw event, e.g. "new_user"
	Title     string `json:"title"`
	Message   string `json:"message,omitempty"`    // content_text (server-truncated, no markup)
	Action    string `json:"action,omitempty"`     // call-to-action label
	URL       string `json:"url,omitempty"`        // absolute
	External  bool   `json:"external,omitempty"`   // URL leaves olx.ba / pik.ba
	ListingID int    `json:"listing_id,omitempty"` // set only for /artikal/ links
	Read      bool   `json:"read"`
	CreatedAt string `json:"created_at,omitempty"` // RFC3339, UTC (raw string if unparseable)
}

// NotificationsPage is one cursor-paginated page of account notifications.
type NotificationsPage struct {
	Notifications []Notification `json:"notifications"`
	Unread        *int           `json:"unread"`                // meta.unread_count; nil when unknown
	NextCursor    string         `json:"next_cursor,omitempty"` // empty on the last page
	PrevCursor    string         `json:"prev_cursor,omitempty"`
	PerPage       int            `json:"per_page"`
}

// NotificationMutationResult summarizes a delete or clear-read action.
// Deleted and Unread are nil when the API did not report them.
type NotificationMutationResult struct {
	Action  string   `json:"action"` // "deleted" | "cleared_read"
	IDs     []string `json:"ids,omitempty"`
	Deleted *int     `json:"deleted"`
	Unread  *int     `json:"unread"`
}

var reNotificationUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidateNotificationID trims id and checks that it is a UUID, the only ID
// format the OLX.ba notifications API accepts.
func ValidateNotificationID(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	if !reNotificationUUID.MatchString(trimmed) {
		return "", fmt.Errorf("invalid notification ID %q: must be a UUID (see the id field of the notifications list)", id)
	}
	return trimmed, nil
}
