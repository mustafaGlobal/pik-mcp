package pik

// OLX.ba account notifications (obavještenja), served by api.olx.ba (no /api
// prefix; the website's olx.ba/api/* is a Nuxt proxy that reshapes responses).
//
// Contract, captured 2026-12-11 with a signed-in account:
//
//	GET  /notifications[?cursor=<next_cursor>]
//	  200 {"data":[Item…],"links":{first,last,prev,next},
//	       "meta":{"path","per_page":20,"next_cursor":<string|null>,"prev_cursor":<string|null>,"unread_count":<int>}}
//	  Laravel cursor pagination: ?page and per_page are ignored; per_page stays 20.
//	  Item: {"id":"<uuid>","olx_notification_id":4,"event":"new_user","title":"…",
//	         "content":"…","content_text":"…","action_title":"OTVORI VODIČ",
//	         "action_url":"/vodic","action_path":"/vodic","read":false,"read_at":null,
//	         "created_at":"2026-12-11T11:50:45.000000Z"}
//	  content/content_text are server-truncated; content may carry markup.
//	  Listing a page does not mark notifications read.
//
//	POST /notifications/delete       {"ids":["<uuid>"]} → 200 {"data":{"deleted":<int>,"unread_count":<int>}}
//	  Non-UUID ids → 422 validation_failed (rejected locally before sending). An unknown UUID → 200 with deleted: 0.
//	POST /notifications/delete-read  {}                 → 200 {"data":{"deleted":<int>,"unread_count":<int>}}

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

type notificationDTO struct {
	ID          string          `json:"id"`
	Event       string          `json:"event"`
	Title       string          `json:"title"`
	Content     string          `json:"content"`
	ContentText string          `json:"content_text"`
	ActionTitle string          `json:"action_title"`
	ActionURL   string          `json:"action_url"`
	ActionPath  string          `json:"action_path"`
	Read        bool            `json:"read"`
	ReadAt      json.RawMessage `json:"read_at"`
	CreatedAt   json.RawMessage `json:"created_at"`
}

type notificationsResponseDTO struct {
	Data []notificationDTO `json:"data"`
	Meta struct {
		PerPage     int             `json:"per_page"`
		NextCursor  *string         `json:"next_cursor"`
		PrevCursor  *string         `json:"prev_cursor"`
		UnreadCount json.RawMessage `json:"unread_count"`
	} `json:"meta"`
}

type notificationMutationResponseDTO struct {
	Data struct {
		Deleted     json.RawMessage `json:"deleted"`
		UnreadCount json.RawMessage `json:"unread_count"`
	} `json:"data"`
}

func (n notificationDTO) toDomain() domain.Notification {
	message := strings.TrimSpace(n.ContentText)
	if message == "" {
		message = strings.TrimSpace(domain.StripHTML(n.Content))
	}
	rawURL := strings.TrimSpace(n.ActionURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(n.ActionPath)
	}
	absURL, external, listingID := resolveNotificationURL(rawURL)
	return domain.Notification{
		ID:        n.ID,
		Category:  n.Event,
		Title:     n.Title,
		Message:   message,
		Action:    n.ActionTitle,
		URL:       absURL,
		External:  external,
		ListingID: listingID,
		Read:      n.Read || !isJSONNull(n.ReadAt),
		CreatedAt: parseNotificationTime(n.CreatedAt),
	}
}

var notificationURLBase = &url.URL{Scheme: "https", Host: "olx.ba", Path: "/"}

// resolveNotificationURL resolves an action URL against https://olx.ba/,
// reports whether it leaves olx.ba/pik.ba, and extracts a listing ID from
// /artikal/ links. Only http and https links are kept: anything else
// (javascript:, mailto:, unparseable) resolves to "".
func resolveNotificationURL(raw string) (abs string, external bool, listingID int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, 0
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return "", false, 0
	}
	u := notificationURLBase.ResolveReference(ref)
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", false, 0
	}
	abs = u.String()
	if !domain.IsPIKHost(u.Hostname()) {
		return abs, true, 0
	}
	if strings.HasPrefix(u.Path, "/artikal/") {
		if id, err := domain.ParseListingID(abs); err == nil {
			listingID = id
		}
	}
	return abs, false, listingID
}

var sarajevoLocation = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/Sarajevo"); err == nil {
		return loc
	}
	return time.FixedZone("CET", 3600)
}()

// parseNotificationTime normalizes created_at to UTC RFC3339. It accepts
// RFC3339 strings, "2006-01-02 15:04:05" in Europe/Sarajevo time, and Unix
// seconds or milliseconds. Anything else non-empty is returned as-is.
func parseNotificationTime(raw json.RawMessage) string {
	if isJSONNull(raw) {
		return ""
	}
	var num json.Number
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return strings.TrimSpace(string(raw))
	}
	switch val := v.(type) {
	case json.Number:
		num = val
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return ""
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
		for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02T15:04:05.999999999"} {
			if t, err := time.ParseInLocation(layout, s, sarajevoLocation); err == nil {
				return t.UTC().Format(time.RFC3339)
			}
		}
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			num = json.Number(s)
		} else {
			return s
		}
	default:
		return strings.TrimSpace(string(raw))
	}
	f, err := num.Float64()
	if err != nil {
		return num.String()
	}
	if f <= 0 {
		return "" // 0 or negative means "unset", not 1970
	}
	secs := int64(f)
	if f > 1e12 {
		secs = int64(f / 1000)
	}
	return time.Unix(secs, 0).UTC().Format(time.RFC3339)
}

func isJSONNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// lenientInt decodes a JSON number (or numeric string) into *int; anything
// else gives nil so callers never mistake a missing count for 0.
func lenientInt(raw json.RawMessage) *int {
	if isJSONNull(raw) {
		return nil
	}
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	n := int(f)
	return &n
}

func decodeNotificationMutation(body []byte, action string, ids []string) domain.NotificationMutationResult {
	res := domain.NotificationMutationResult{Action: action, IDs: ids}
	var dto notificationMutationResponseDTO
	if err := json.Unmarshal(body, &dto); err == nil {
		res.Deleted = lenientInt(dto.Data.Deleted)
		res.Unread = lenientInt(dto.Data.UnreadCount)
	}
	return res
}

// ListNotifications implements port.PikNotificationsGateway.
func (c *Client) ListNotifications(ctx context.Context, cursor string) (domain.NotificationsPage, error) {
	endpoint := c.baseURL() + "/notifications"
	if cur := strings.TrimSpace(cursor); cur != "" {
		endpoint += "?cursor=" + url.QueryEscape(cur)
	}
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.NotificationsPage{}, err
	}
	var resp notificationsResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		return domain.NotificationsPage{}, fmt.Errorf("error decoding notifications JSON: %w", err)
	}
	items := make([]domain.Notification, 0, len(resp.Data))
	for _, n := range resp.Data {
		items = append(items, n.toDomain())
	}
	page := domain.NotificationsPage{
		Notifications: items,
		Unread:        lenientInt(resp.Meta.UnreadCount),
		PerPage:       resp.Meta.PerPage,
	}
	if resp.Meta.NextCursor != nil {
		page.NextCursor = *resp.Meta.NextCursor
	}
	if resp.Meta.PrevCursor != nil {
		page.PrevCursor = *resp.Meta.PrevCursor
	}
	return page, nil
}

// DeleteNotification implements port.PikNotificationsGateway.
func (c *Client) DeleteNotification(ctx context.Context, id string) (domain.NotificationMutationResult, error) {
	validID, err := domain.ValidateNotificationID(id)
	if err != nil {
		return domain.NotificationMutationResult{}, err
	}
	payload, err := json.Marshal(map[string][]string{"ids": {validID}})
	if err != nil {
		return domain.NotificationMutationResult{}, err
	}
	// Mutations are not retried on 5xx or network errors (see retryable), so
	// a delete is sent at most once unless the API rate-limits it with 429.
	body, err := c.doAuthed(ctx, http.MethodPost, c.baseURL()+"/notifications/delete", payload, true, true)
	if err != nil {
		return domain.NotificationMutationResult{}, fmt.Errorf("deleting notification %s: %w", validID, err)
	}
	res := decodeNotificationMutation(body, "deleted", []string{validID})
	if res.Deleted != nil && *res.Deleted == 0 {
		// The API answers 200 with deleted: 0 for an unknown or already deleted ID.
		return domain.NotificationMutationResult{}, fmt.Errorf("notification %s not found or already deleted", validID)
	}
	// res.Deleted == nil: the API accepted the request without reporting a
	// count. Callers see deleted: null rather than a guessed number.
	return res, nil
}

// ClearReadNotifications implements port.PikNotificationsGateway.
func (c *Client) ClearReadNotifications(ctx context.Context) (domain.NotificationMutationResult, error) {
	body, err := c.doAuthed(ctx, http.MethodPost, c.baseURL()+"/notifications/delete-read", []byte("{}"), true, true)
	if err != nil {
		return domain.NotificationMutationResult{}, err
	}
	return decodeNotificationMutation(body, "cleared_read", nil), nil
}
