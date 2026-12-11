package pik

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const notificationsListFixture = `{
  "data": [
    {
      "id": "9310885c-460b-4126-ae07-5b86d65c0dd9",
      "olx_notification_id": 4,
      "event": "new_user",
      "title": "Dobrodošli na PIK.BA!",
      "content": "<p>Čestitamo! Uspješno ste izvršili registraciju...</p>",
      "content_text": "Čestitamo! Uspješno ste izvršili registraciju...",
      "action_title": "OTVORI VODIČ",
      "action_url": "/vodic",
      "action_path": "/vodic",
      "read": false,
      "read_at": null,
      "created_at": "2026-12-11T11:50:45.000000Z"
    },
    {
      "id": "0f8fad5b-d9cb-469f-a165-70867728950e",
      "olx_notification_id": 4,
      "event": "listing_question",
      "title": "Novo pitanje",
      "content": "Neko je postavio pitanje...",
      "content_text": "Neko je postavio pitanje...",
      "action_title": "OTVORI",
      "action_url": "/artikal/79571154",
      "action_path": "/artikal/79571154",
      "read": true,
      "read_at": "2026-12-11T12:00:00.000000Z",
      "created_at": "2026-12-10T09:00:00.000000Z"
    }
  ],
  "links": {"first": null, "last": null, "prev": null, "next": "https://api.olx.ba/notifications?cursor=eyJpZCI6MX0"},
  "meta": {"path": "https://api.olx.ba/notifications", "per_page": 20, "next_cursor": "eyJpZCI6MX0", "prev_cursor": null, "unread_count": 1}
}`

const notificationsEmptyFixture = `{"data":[],"links":{"first":null,"last":null,"prev":null,"next":null},"meta":{"path":"https://api.olx.ba/notifications","per_page":20,"next_cursor":null,"prev_cursor":null,"unread_count":0}}`

type notifRecorder struct {
	mu       sync.Mutex
	requests []string
	bodies   []string
}

func (r *notifRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *notifRecorder) last() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1], r.bodies[len(r.bodies)-1]
}

func TestNotificationsListDeleteAndClearRead(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-notif")

	const unknownID = "11111111-2222-3333-4444-555555555555"
	const invalidID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	var (
		rec           notifRecorder
		listBody      = notificationsListFixture
		clearBody     = `{"data":{"deleted":3,"unread_count":2}}`
		deleteNoCount bool
		mu            sync.Mutex
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-notif" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.requests = append(rec.requests, r.Method+" "+r.URL.RequestURI())
		rec.bodies = append(rec.bodies, string(body))
		rec.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/notifications":
			_, _ = io.WriteString(w, listBody)
		case "/notifications/delete":
			switch {
			case deleteNoCount:
				_, _ = io.WriteString(w, `ok`)
			case strings.Contains(string(body), unknownID):
				_, _ = io.WriteString(w, `{"data":{"deleted":0,"unread_count":1}}`)
			case strings.Contains(string(body), invalidID):
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"error":"validation_failed","errors":{"ids.0":"The ids.0 must be a valid UUID."}}`)
			default:
				_, _ = io.WriteString(w, `{"data":{"deleted":1,"unread_count":2}}`)
			}
		case "/notifications/delete-read":
			_, _ = io.WriteString(w, clearBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := newSellerTestClient(srv.URL, t.TempDir(), false)
	ctx := context.Background()

	page, err := c.ListNotifications(ctx, "")
	if err != nil {
		t.Fatalf("ListNotifications: %v", err)
	}
	if req, _ := rec.last(); req != "GET /notifications" {
		t.Fatalf("list request = %q", req)
	}
	if len(page.Notifications) != 2 {
		t.Fatalf("got %d notifications", len(page.Notifications))
	}
	n0 := page.Notifications[0]
	if n0.ID != "9310885c-460b-4126-ae07-5b86d65c0dd9" || n0.Category != "new_user" || n0.Title != "Dobrodošli na PIK.BA!" ||
		n0.Action != "OTVORI VODIČ" || n0.URL != "https://olx.ba/vodic" || n0.Read || n0.CreatedAt != "2026-12-11T11:50:45Z" ||
		n0.Message != "Čestitamo! Uspješno ste izvršili registraciju..." || n0.External || n0.ListingID != 0 {
		t.Fatalf("item 0 = %+v", n0)
	}
	n1 := page.Notifications[1]
	if n1.URL != "https://olx.ba/artikal/79571154" || n1.ListingID != 79571154 || !n1.Read {
		t.Fatalf("item 1 = %+v", n1)
	}
	if page.Unread == nil || *page.Unread != 1 || page.NextCursor != "eyJpZCI6MX0" || page.PrevCursor != "" || page.PerPage != 20 {
		t.Fatalf("page meta = unread %v next %q prev %q per_page %d", page.Unread, page.NextCursor, page.PrevCursor, page.PerPage)
	}

	if _, err := c.ListNotifications(ctx, "eyJpZCI6MX0="); err != nil {
		t.Fatalf("ListNotifications cursor: %v", err)
	}
	if req, _ := rec.last(); req != "GET /notifications?cursor=eyJpZCI6MX0%3D" {
		t.Fatalf("cursor request = %q", req)
	}

	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	res, err := c.DeleteNotification(ctx, id)
	if err != nil {
		t.Fatalf("DeleteNotification: %v", err)
	}
	req, body := rec.last()
	if req != "POST /notifications/delete" || body != `{"ids":["`+id+`"]}` {
		t.Fatalf("delete request = %q body %q", req, body)
	}
	if res.Action != "deleted" || len(res.IDs) != 1 || res.IDs[0] != id || res.Deleted == nil || *res.Deleted != 1 || res.Unread == nil || *res.Unread != 2 {
		t.Fatalf("delete result = %+v", res)
	}

	res, err = c.ClearReadNotifications(ctx)
	if err != nil {
		t.Fatalf("ClearReadNotifications: %v", err)
	}
	req, body = rec.last()
	if req != "POST /notifications/delete-read" || body != "{}" {
		t.Fatalf("clear request = %q body %q", req, body)
	}
	if res.Action != "cleared_read" || res.Deleted == nil || *res.Deleted != 3 || res.Unread == nil || *res.Unread != 2 {
		t.Fatalf("clear result = %+v", res)
	}

	// Review Focus #1: malformed IDs never reach the API.
	before := rec.count()
	for _, bad := range []string{"12345", "", "https://olx.ba/artikal/79571154"} {
		if _, err := c.DeleteNotification(ctx, bad); err == nil || !strings.Contains(err.Error(), "must be a UUID") {
			t.Fatalf("DeleteNotification(%q) err = %v", bad, err)
		}
	}
	if rec.count() != before {
		t.Fatalf("malformed IDs sent %d requests", rec.count()-before)
	}

	// Review Focus #5: deleted == 0 reads as not found.
	if _, err := c.DeleteNotification(ctx, unknownID); err == nil || !strings.Contains(err.Error(), "not found or already deleted") {
		t.Fatalf("DeleteNotification(unknown) err = %v", err)
	}
	// A 422 keeps the real API error instead of claiming "not found".
	_, err = c.DeleteNotification(ctx, invalidID)
	if err == nil || strings.Contains(err.Error(), "not found or already deleted") || !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), invalidID) {
		t.Fatalf("DeleteNotification(422) err = %v, want wrapped ErrValidation", err)
	}
	// A 200 without a count is accepted, with Deleted left nil.
	mu.Lock()
	deleteNoCount = true
	mu.Unlock()
	res, err = c.DeleteNotification(ctx, id)
	if err != nil || res.Deleted != nil || res.Unread != nil {
		t.Fatalf("DeleteNotification(no count) = %+v, %v", res, err)
	}
	mu.Lock()
	deleteNoCount = false
	mu.Unlock()

	// Review Focus #4: null, missing or undecodable counts are nil, not 0.
	for _, b := range []string{`{"data":{"deleted":null,"unread_count":null}}`, `{}`, `ok`} {
		mu.Lock()
		clearBody = b
		mu.Unlock()
		res, err := c.ClearReadNotifications(ctx)
		if err != nil {
			t.Fatalf("ClearReadNotifications(%s): %v", b, err)
		}
		if res.Deleted != nil || res.Unread != nil {
			t.Fatalf("ClearReadNotifications(%s) = %+v, want nil counts", b, res)
		}
	}

	// Review Focus #2: an empty page encodes notifications as [].
	mu.Lock()
	listBody = notificationsEmptyFixture
	mu.Unlock()
	page, err = c.ListNotifications(ctx, "")
	if err != nil {
		t.Fatalf("ListNotifications empty: %v", err)
	}
	raw, _ := json.Marshal(page)
	if !strings.Contains(string(raw), `"notifications":[]`) || page.Unread == nil || *page.Unread != 0 || page.NextCursor != "" {
		t.Fatalf("empty page = %s", raw)
	}
}

func TestParseNotificationTime(t *testing.T) {
	cases := map[string]string{
		`"2026-12-03T14:05:00+01:00"`:   "2026-12-03T13:05:00Z",
		`"2026-12-11T11:50:45.000000Z"`: "2026-12-11T11:50:45Z",
		`"2026-12-03 14:05:00"`:         "2026-12-03T13:05:00Z",
		`"2026-12-03T14:05:00"`:         "2026-12-03T13:05:00Z",
		`"2026-07-03T14:05:00.000000"`:  "2026-07-03T12:05:00Z",
		`0`:                             "",
		`-5`:                            "",
		`1764766800`:                    "2025-12-03T13:00:00Z",
		`1764766800000`:                 "2025-12-03T13:00:00Z",
		`"juče"`:                        "juče",
		`null`:                          "",
		``:                              "",
	}
	for in, want := range cases {
		if got := parseNotificationTime(json.RawMessage(in)); got != want {
			t.Errorf("parseNotificationTime(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveNotificationURL(t *testing.T) {
	cases := []struct {
		in        string
		url       string
		external  bool
		listingID int
	}{
		{"", "", false, 0},
		{"/vodic", "https://olx.ba/vodic", false, 0},
		{"/artikal/79571154", "https://olx.ba/artikal/79571154", false, 79571154},
		{"https://www.pik.ba/artikal/laptop-79571154", "https://www.pik.ba/artikal/laptop-79571154", false, 79571154},
		{"https://example.com/promo", "https://example.com/promo", true, 0},
		{"https://notolx.ba/artikal/1", "https://notolx.ba/artikal/1", true, 0},
		{"https://olx.ba.evil.example/x", "https://olx.ba.evil.example/x", true, 0},
		{"vodic", "https://olx.ba/vodic", false, 0},
		{"artikal/79571154", "https://olx.ba/artikal/79571154", false, 79571154},
		{"//pik.ba/artikal/5", "https://pik.ba/artikal/5", false, 5},
		{"HTTPS://OLX.BA/profil/x", "https://OLX.BA/profil/x", false, 0},
		{"javascript:alert(1)", "", false, 0},
		{"mailto:podrska@olx.ba", "", false, 0},
		{"ftp://olx.ba/file", "", false, 0},
		{"http://[::1", "", false, 0},
	}
	for _, tc := range cases {
		u, ext, id := resolveNotificationURL(tc.in)
		if u != tc.url || ext != tc.external || id != tc.listingID {
			t.Errorf("resolveNotificationURL(%q) = %q %v %d, want %q %v %d", tc.in, u, ext, id, tc.url, tc.external, tc.listingID)
		}
	}
}
