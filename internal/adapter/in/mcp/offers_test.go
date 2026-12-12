package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func connectOffersTestServer(t *testing.T, gw port.PikGateway, writes bool) *mcpsdk.ClientSession {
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

func TestMCPOffersGatingConfirmAndAudit(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "tok-mcp-offers")

	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversations/44/offer" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"data":{"id":9,"price":120,"status":"pending"}}`)
		case http.MethodPost, http.MethodPut:
			writes.Add(1)
			_, _ = io.WriteString(w, `{"message":"OK"}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer api.Close()
	gw := pik.NewClientWithOptions(port.HTTPOptions{BaseURL: api.URL, CacheDir: t.TempDir(), NoCache: true, RPS: 100, Concurrency: 4})
	ctx := context.Background()

	ro := connectOffersTestServer(t, gw, false)
	tools, err := ro.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := map[string]*mcpsdk.Tool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = tool
	}
	if names["list_offers"] == nil {
		t.Fatal("read-only server must expose list_offers")
	}
	for _, w := range []string{"send_offer", "accept_offer", "decline_offer"} {
		if names[w] != nil {
			t.Fatalf("read-only server must not expose %s", w)
		}
	}
	res, err := ro.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_offers", Arguments: map[string]any{"conversation_id": 44}})
	if err != nil || res.IsError {
		t.Fatalf("list_offers: err=%v res=%+v", err, res)
	}
	res, err = ro.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_offers", Arguments: map[string]any{"conversation_id": 0}})
	if err == nil && !res.IsError {
		t.Fatal("list_offers with conversation_id=0 must fail")
	}

	rw := connectOffersTestServer(t, gw, true)
	tools, err = rw.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools rw: %v", err)
	}
	names = map[string]*mcpsdk.Tool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = tool
	}
	decline := names["decline_offer"]
	if decline == nil || decline.Annotations == nil || decline.Annotations.DestructiveHint == nil || !*decline.Annotations.DestructiveHint {
		t.Fatalf("decline_offer must be registered as destructive: %+v", decline)
	}
	if names["send_offer"] == nil || names["accept_offer"] == nil {
		t.Fatal("write server must expose send_offer and accept_offer")
	}

	call := func(name string, args map[string]any) bool {
		t.Helper()
		r, err := rw.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		return err == nil && !r.IsError
	}
	if call("send_offer", map[string]any{"conversation_id": 44, "price": 120}) {
		t.Fatal("send_offer without confirm must fail")
	}
	if call("send_offer", map[string]any{"conversation_id": 44, "price": -1, "confirm": true}) {
		t.Fatal("send_offer with negative price must fail")
	}
	if call("accept_offer", map[string]any{"conversation_id": 44}) || call("decline_offer", map[string]any{"conversation_id": 44}) {
		t.Fatal("accept/decline without confirm must fail")
	}
	if writes.Load() != 0 {
		t.Fatalf("refused calls must not reach the API, got %d writes", writes.Load())
	}
	if !call("send_offer", map[string]any{"conversation_id": 44, "price": 120, "confirm": true}) {
		t.Fatal("send_offer with confirm=true failed")
	}
	for _, name := range []string{"accept_offer", "decline_offer"} {
		if !call(name, map[string]any{"conversation_id": 44, "confirm": true}) {
			t.Fatalf("%s with confirm=true failed", name)
		}
	}
	if writes.Load() != 3 {
		t.Fatalf("want 3 writes, got %d", writes.Load())
	}

	f, err := os.Open(filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()
	outcomes := map[string][]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("decode audit: %v", err)
		}
		if e.Target != "conversation:44" {
			t.Fatalf("audit entry must target the conversation: %+v", e)
		}
		outcomes[e.Tool] = append(outcomes[e.Tool], e.Outcome)
	}
	want := map[string][]string{
		"send_offer":    {"denied_confirm", "error", "success"},
		"accept_offer":  {"denied_confirm", "success"},
		"decline_offer": {"denied_confirm", "success"},
	}
	for tool, w := range want {
		got := outcomes[tool]
		if len(got) != len(w) {
			t.Fatalf("%s audit outcomes = %v, want %v", tool, got, w)
		}
		for i := range w {
			if got[i] != w[i] {
				t.Fatalf("%s audit outcomes = %v, want %v", tool, got, w)
			}
		}
	}
}
