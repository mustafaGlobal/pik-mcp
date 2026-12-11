package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestMCPNotificationsReadWriteGatingAndAudit(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "tok-mcp-notif")

	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	var (
		mu    sync.Mutex
		posts []string
	)
	postCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(posts)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/notifications":
			_, _ = io.WriteString(w, `{"data":[
				{"id":"9310885c-460b-4126-ae07-5b86d65c0dd9","event":"new_user","title":"Dobrodošli na PIK.BA!","content_text":"Čestitamo!","action_title":"OTVORI VODIČ","action_url":"/vodic","read":false,"read_at":null,"created_at":"2026-12-11T11:50:45.000000Z"},
				{"id":"`+id+`","event":"listing_question","title":"Novo pitanje","action_url":"/artikal/79571154","read":true,"read_at":"2026-12-11T12:00:00.000000Z","created_at":"2026-12-10T09:00:00.000000Z"}
			],"links":{},"meta":{"per_page":20,"next_cursor":null,"prev_cursor":null,"unread_count":1}}`)
		case r.Method == http.MethodPost && (r.URL.Path == "/notifications/delete" || r.URL.Path == "/notifications/delete-read"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			posts = append(posts, r.URL.Path+" "+string(body))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"data":{"deleted":1,"unread_count":1}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{
		BaseURL:     api.URL,
		CacheDir:    t.TempDir(),
		NoCache:     true,
		RPS:         100,
		Concurrency: 4,
	})
	ctx := context.Background()

	connect := func(enableWrites bool) *mcpsdk.ClientSession {
		srv := NewServerWithOptions(gw, ServerOptions{EnableWrites: enableWrites})
		ct, st := mcpsdk.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatalf("connect server: %v", err)
		}
		sess, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("connect client: %v", err)
		}
		t.Cleanup(func() { sess.Close() })
		return sess
	}

	// Read-only server: list only.
	ro := connect(false)
	roTools, err := ro.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	roSet := map[string]*mcpsdk.Tool{}
	for _, tool := range roTools.Tools {
		roSet[tool.Name] = tool
	}
	if tool := roSet["list_notifications"]; tool == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("read-only server must expose read-only list_notifications, got %+v", tool)
	}
	for _, forbidden := range []string{"delete_notification", "clear_read_notifications"} {
		if roSet[forbidden] != nil {
			t.Fatalf("read-only server must not expose %q", forbidden)
		}
	}
	listRes, err := ro.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_notifications", Arguments: map[string]any{}})
	if err != nil || listRes.IsError {
		t.Fatalf("list_notifications failed: err=%v res=%+v", err, listRes)
	}
	var page domain.NotificationsPage
	if err := json.Unmarshal([]byte(assertToolText(t, listRes)), &page); err != nil {
		t.Fatalf("decode list_notifications: %v", err)
	}
	if !strings.Contains(listTool(t, ro, "list_notifications").Description, "external") {
		t.Fatal("list_notifications description should explain the external flag")
	}
	if len(page.Notifications) != 2 || page.Notifications[1].ListingID != 79571154 || page.Unread == nil || *page.Unread != 1 {
		t.Fatalf("unexpected list_notifications page: %+v", page)
	}

	// Write server.
	rw := connect(true)
	rwTools, err := rw.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools rw: %v", err)
	}
	for _, tool := range rwTools.Tools {
		if tool.Name == "delete_notification" || tool.Name == "clear_read_notifications" {
			if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Fatalf("%s must be annotated destructive", tool.Name)
			}
		}
	}

	call := func(name string, args map[string]any) *mcpsdk.CallToolResult {
		t.Helper()
		res, err := rw.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}

	// Without confirm: refused, no request.
	res := call("delete_notification", map[string]any{"id": id, "confirm": false})
	if !res.IsError || !strings.Contains(assertToolText(t, res), "confirm=true") || postCount() != 0 {
		t.Fatalf("delete without confirm: res=%+v posts=%d", res, postCount())
	}
	res = call("clear_read_notifications", map[string]any{})
	if !res.IsError || !strings.Contains(assertToolText(t, res), "confirm=true") || postCount() != 0 {
		t.Fatalf("clear without confirm: res=%+v posts=%d", res, postCount())
	}

	// Review Focus #1: malformed ID, even with confirm, never reaches the API.
	res = call("delete_notification", map[string]any{"id": "12345", "confirm": true})
	if !res.IsError || !strings.Contains(assertToolText(t, res), "must be a UUID") || postCount() != 0 {
		t.Fatalf("delete 12345: res=%+v posts=%d", res, postCount())
	}

	res = call("delete_notification", map[string]any{"id": id, "confirm": true})
	if res.IsError || postCount() != 1 || posts[0] != `/notifications/delete {"ids":["`+id+`"]}` {
		t.Fatalf("delete: res=%+v posts=%v", res, posts)
	}

	res = call("clear_read_notifications", map[string]any{"confirm": true})
	if res.IsError || postCount() != 2 || posts[1] != "/notifications/delete-read {}" {
		t.Fatalf("clear: res=%+v posts=%v", res, posts)
	}
	var mut domain.NotificationMutationResult
	if err := json.Unmarshal([]byte(assertToolText(t, res)), &mut); err != nil || mut.Action != "cleared_read" {
		t.Fatalf("clear result: %v %+v", err, mut)
	}

	f, err := os.Open(filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()
	var outcomes []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var entry AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &entry); err != nil {
			t.Fatalf("decode audit entry: %v", err)
		}
		line := entry.Tool + "=" + entry.Outcome
		if entry.Target != "" {
			line += " target=" + entry.Target
		}
		if entry.Count != nil {
			line += fmt.Sprintf(" count=%d", *entry.Count)
		}
		outcomes = append(outcomes, line)
	}
	want := []string{
		"delete_notification=confirm_required target=" + id,
		"clear_read_notifications=confirm_required",
		"delete_notification=error target=12345",
		"delete_notification=success target=" + id + " count=1",
		"clear_read_notifications=success count=1",
	}
	if strings.Join(outcomes, ",") != strings.Join(want, ",") {
		t.Fatalf("audit outcomes = %v, want %v", outcomes, want)
	}
}

func listTool(t *testing.T, sess *mcpsdk.ClientSession, name string) *mcpsdk.Tool {
	t.Helper()
	res, err := sess.ListTools(context.Background(), &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not listed", name)
	return nil
}
