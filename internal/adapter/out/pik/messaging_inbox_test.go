package pik

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func inboxPage(page, last int, seen []bool, unread []int) string {
	items := make([]string, 0, len(seen))
	for i := range seen {
		items = append(items, fmt.Sprintf(`{"id":%d,"seen":%t,"unread_messages":%d,"sender":{"id":1,"username":"u"}}`, page*100+i, seen[i], unread[i]))
	}
	return fmt.Sprintf(`{"data":[%s],"meta":{"current_page":%d,"last_page":%d}}`, strings.Join(items, ","), page, last)
}

func TestListConversationsUnreadAndQuestions(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-inbox")

	var mu sync.Mutex
	var paths []string
	lastInboxPage := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		last := lastInboxPage
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/conversations":
			var page int
			fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
			_, _ = w.Write([]byte(inboxPage(page, last, []bool{true, false, true}, []int{0, 0, 3})))
		case "/user/questions":
			if r.URL.Query().Get("page") == "9" {
				_, _ = w.Write([]byte(`{"data":[],"meta":{"current_page":9,"last_page":2}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[
				{"id":11,"question":"Je li\u0000 dostupno?","user":{"id":5,"username":"kupac"},"listing":{"id":77,"title":"Bicikl"},"reply":[],"created_at":1796148964},
				{"id":12,"question":"Cijena?","user_id":6,"listing_id":78,"reply":[{"id":13,"question":"Fiksna"}],"created_at":"2026-12-01 19:16:04"},
				{"question":"bez id"}
			],"meta":{"current_page":1,"last_page":2,"per_page":15,"total":17}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	ctx := context.Background()

	unread, err := client.ListConversations(ctx, "unread", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if unread.Filter != "unread" || unread.ScannedPages != 2 || unread.Truncated || unread.HasMore {
		t.Fatalf("unread scan = %+v", unread)
	}
	if len(unread.Conversations) != 4 || unread.Conversations[0].ID != 101 || unread.Conversations[1].ID != 102 {
		t.Fatalf("unread conversations = %+v", unread.Conversations)
	}

	mu.Lock()
	lastInboxPage = 50
	paths = nil
	mu.Unlock()
	capped, err := client.ListConversations(ctx, "unread", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	if !capped.Truncated || !capped.HasMore || capped.NextPage != 13 || capped.ScannedPages != domain.MaxUnreadScanPages {
		t.Fatalf("capped unread = %+v", capped)
	}
	mu.Lock()
	if len(paths) != domain.MaxUnreadScanPages || paths[0] != "/conversations?page=3" {
		t.Fatalf("scan paths = %v", paths)
	}
	mu.Unlock()

	qs, err := client.ListConversations(ctx, "questions", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if qs.Filter != "questions" || len(qs.Questions) != 2 || !qs.HasMore || qs.Conversations == nil {
		t.Fatalf("questions inbox = %+v", qs)
	}
	q0, q1 := qs.Questions[0], qs.Questions[1]
	if q0.ID != 11 || q0.Question != "Je li dostupno?" || *q0.ListingID != 77 || q0.ListingURL != "https://olx.ba/artikal/77" || q0.Answered || q0.AskerUsername != "kupac" {
		t.Fatalf("question 0 = %+v", q0)
	}
	if q0.CreatedAt != "2026-12-01T18:16:04Z" || q1.CreatedAt != "2026-12-01T18:16:04Z" {
		t.Fatalf("created_at = %q / %q", q0.CreatedAt, q1.CreatedAt)
	}
	if !q1.Answered || q1.ReplyCount != 1 || *q1.AskerID != 6 || *q1.ListingID != 78 {
		t.Fatalf("question 1 = %+v", q1)
	}
	raw, _ := json.Marshal(qs)
	if !strings.Contains(string(raw), `"conversations":[]`) {
		t.Fatalf("questions mode must encode conversations as []: %s", raw)
	}

	past, err := client.ListConversations(ctx, "questions", "", 9)
	if err != nil || past.Warning != "page 9 is past last page 2" || len(past.Questions) != 0 {
		t.Fatalf("questions past end = %+v %v", past, err)
	}

	mu.Lock()
	paths = nil
	mu.Unlock()
	for _, tc := range []struct {
		filter, query string
		page          int
	}{{"unseen", "", 1}, {"unread", "golf", 1}, {"questions", "x", 1}, {"inbox", "", 10001}, {"inbox", "", -1}} {
		if _, err := client.ListConversations(ctx, tc.filter, tc.query, tc.page); err == nil {
			t.Fatalf("ListConversations(%q,%q,%d) must fail", tc.filter, tc.query, tc.page)
		}
	}
	mu.Lock()
	if len(paths) != 0 {
		t.Fatalf("invalid input made HTTP calls: %v", paths)
	}
	mu.Unlock()
}

type saveServer struct {
	mu        sync.Mutex
	saved     bool
	lastPath  string
	ignore    bool // POST changes nothing
	noMeta    bool
	posts     int
	lastBody  string
	failPostS int
}

func (s *saveServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/conversations/42/messages":
		if s.noMeta {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		fmt.Fprintf(w, `{"data":[],"meta":{"saved":%t,"current_page":1,"last_page":1}}`, s.saved)
	case r.Method == http.MethodPost && (r.URL.Path == "/conversations/42/save" || r.URL.Path == "/conversations/42/delete-save"):
		s.posts++
		s.lastPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		s.lastBody = string(b)
		if s.failPostS != 0 {
			w.WriteHeader(s.failPostS)
			_, _ = w.Write([]byte(`{"message":"Razgovor ne postoji."}`))
			return
		}
		// Live behaviour (2026-12-12): .../save always saves, whatever the
		// body; .../delete-save unsaves.
		if !s.ignore {
			s.saved = r.URL.Path == "/conversations/42/save"
		}
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestSetConversationSaved(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-save")
	ctx := context.Background()

	run := func(s *saveServer, saved bool) (domain.ConversationSaveResult, error) {
		srv := httptest.NewServer(http.HandlerFunc(s.handler))
		defer srv.Close()
		client := newSellerTestClient(srv.URL, t.TempDir(), true)
		var _ port.PikConversationSaveGateway = client
		return client.SetConversationSaved(ctx, 42, saved)
	}

	// Save posts to .../save.
	s := &saveServer{}
	res, err := run(s, true)
	if err != nil || !res.Changed || res.Saved == nil || !*res.Saved || res.Action != "save" || s.lastPath != "/conversations/42/save" {
		t.Fatalf("save: res=%+v err=%v path=%s", res, err, s.lastPath)
	}

	// Unsave posts to .../delete-save.
	s = &saveServer{saved: true}
	res, err = run(s, false)
	if err != nil || !res.Changed || *res.Saved || res.Action != "unsave" || s.posts != 1 || s.lastPath != "/conversations/42/delete-save" {
		t.Fatalf("unsave: res=%+v err=%v posts=%d path=%s", res, err, s.posts, s.lastPath)
	}

	// Already in the requested state: no POST at all.
	s = &saveServer{saved: true}
	res, err = run(s, true)
	if err != nil || res.Changed || s.posts != 0 || !*res.Saved {
		t.Fatalf("idempotent save: res=%+v err=%v posts=%d", res, err, s.posts)
	}

	// The API accepted but nothing changed: report it as an error.
	s = &saveServer{ignore: true}
	res, err = run(s, true)
	if err == nil || res.Saved == nil || *res.Saved {
		t.Fatalf("ignored save must fail: res=%+v err=%v", res, err)
	}

	// No meta.saved: one POST, state reported unknown.
	s = &saveServer{noMeta: true}
	res, err = run(s, true)
	if err != nil || res.Saved != nil || !res.Changed || s.posts != 1 {
		t.Fatalf("unknown state: res=%+v err=%v posts=%d", res, err, s.posts)
	}

	// API errors pass through wrapped.
	s = &saveServer{failPostS: http.StatusUnprocessableEntity}
	_, err = run(s, true)
	var apiErr *port.APIError
	if err == nil || !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "save conversation 42") {
		t.Fatalf("want wrapped APIError, got %v", err)
	}

	// Invalid ID fails before HTTP.
	s = &saveServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP call %s", r.URL.Path)
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	if _, err := client.SetConversationSaved(ctx, 0, true); err == nil {
		t.Fatal("conversation 0 must fail")
	}
}
