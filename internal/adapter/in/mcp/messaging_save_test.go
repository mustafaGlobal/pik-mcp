package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func connectInboxTestServer(t *testing.T, gw port.PikGateway, writes bool) *mcpsdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := NewServerWithOptions(gw, ServerOptions{EnableWrites: writes})
	ct, st := mcpsdk.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect server: %v", err)
	}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestMCPConversationFiltersAndSave(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "tok-mcp-inbox")

	var mu sync.Mutex
	saved := false
	posts := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/conversations":
			_, _ = w.Write([]byte(`{"data":[{"id":1,"seen":true},{"id":2,"seen":false,"unread_messages":1}],"meta":{"current_page":1,"last_page":1}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/user/questions":
			_, _ = w.Write([]byte(`{"data":[{"id":7,"question":"Dostupno?","listing_id":3}],"meta":{"current_page":1,"last_page":1,"total":1}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/conversations/9/messages":
			fmt.Fprintf(w, `{"data":[],"meta":{"saved":%t}}`, saved)
		case r.Method == http.MethodPost && r.URL.Path == "/conversations/9/save":
			posts++
			saved = !saved
			_, _ = w.Write([]byte(`{"message":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	gw := pik.NewClientWithOptions(port.HTTPOptions{BaseURL: api.URL, CacheDir: t.TempDir(), NoCache: true, RPS: 100, Concurrency: 4})
	ctx := context.Background()

	ro := connectInboxTestServer(t, gw, false)
	call := func(s *mcpsdk.ClientSession, name string, args map[string]any) *mcpsdk.CallToolResult {
		t.Helper()
		res, err := s.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}

	var list domain.ConversationList
	if res := call(ro, "list_conversations", map[string]any{"filter": "unread"}); res.IsError {
		t.Fatalf("unread: %+v", res)
	} else if err := json.Unmarshal([]byte(assertToolText(t, res)), &list); err != nil || len(list.Conversations) != 1 || list.Conversations[0].ID != 2 {
		t.Fatalf("unread list = %+v err=%v", list, err)
	}
	list = domain.ConversationList{}
	if res := call(ro, "list_conversations", map[string]any{"filter": "questions"}); res.IsError {
		t.Fatalf("questions: %+v", res)
	} else if err := json.Unmarshal([]byte(assertToolText(t, res)), &list); err != nil || len(list.Questions) != 1 || list.Questions[0].ID != 7 {
		t.Fatalf("questions list = %+v err=%v", list, err)
	}
	for _, args := range []map[string]any{{"filter": "unseen"}, {"page": 10001}, {"filter": "unread", "query": "golf"}} {
		if res, err := ro.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_conversations", Arguments: args}); err == nil && !res.IsError {
			t.Fatalf("args %v must fail", args)
		}
	}

	// Write tools are hidden without --enable-writes.
	tools, err := ro.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "save_conversation" || tool.Name == "unsave_conversation" {
			t.Fatalf("%s must not be registered read-only", tool.Name)
		}
	}

	rw := connectInboxTestServer(t, gw, true)
	tools, err = rw.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, tool := range tools.Tools {
		if tool.Name == "save_conversation" || tool.Name == "unsave_conversation" {
			found++
			a := tool.Annotations
			if a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || !a.IdempotentHint {
				t.Fatalf("%s annotations = %+v", tool.Name, a)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d save tools", found)
	}

	var res domain.ConversationSaveResult
	if r := call(rw, "save_conversation", map[string]any{"conversation_id": 9}); r.IsError {
		t.Fatalf("save: %+v", r)
	} else if err := json.Unmarshal([]byte(assertToolText(t, r)), &res); err != nil || res.Saved == nil || !*res.Saved || !res.Changed {
		t.Fatalf("save result = %+v err=%v", res, err)
	}
	if r := call(rw, "save_conversation", map[string]any{"conversation_id": 9}); r.IsError {
		t.Fatalf("save again: %+v", r)
	}
	if r := call(rw, "unsave_conversation", map[string]any{"conversation_id": 9}); r.IsError {
		t.Fatalf("unsave: %+v", r)
	}
	if r := call(rw, "unsave_conversation", map[string]any{"conversation_id": 0}); !r.IsError {
		t.Fatal("conversation_id 0 must fail")
	}
	mu.Lock()
	if posts != 2 || saved {
		t.Fatalf("posts=%d saved=%t, want 2 posts and unsaved", posts, saved)
	}
	mu.Unlock()

	entries := readAuditEntries(t, filepath.Join(cfgDir, "audit.jsonl"))
	var outcomes []string
	for _, e := range entries {
		if e.Tool != "save_conversation" && e.Tool != "unsave_conversation" {
			continue
		}
		outcomes = append(outcomes, e.Tool+":"+e.Outcome)
		if e.Outcome == "success" && e.Target != "conversation:9" {
			t.Fatalf("audit entry must target the conversation: %+v", e)
		}
	}
	want := []string{"save_conversation:success", "save_conversation:success", "unsave_conversation:success", "unsave_conversation:error"}
	if fmt.Sprint(outcomes) != fmt.Sprint(want) {
		t.Fatalf("audit outcomes = %v, want %v", outcomes, want)
	}
}
