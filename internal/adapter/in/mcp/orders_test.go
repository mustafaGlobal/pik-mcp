package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestMCPOrdersReadWriteConfirmAndAudit(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "tok-mcp-orders")

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/delivery":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":                      3711066,
						"custom_code":             "OLX3711066",
						"original_price":          450,
						"original_delivery_price": 11,
						"total_price":             "461,00",
						"status":                  map[string]any{"id": 1, "title": "Odobreno"},
						"buyer":                   map[string]any{"username": "mustafa1234567"},
						"seller":                  map[string]any{"username": "vujs"},
					},
				},
				"meta": map[string]any{"current_page": 1, "last_page": 1, "per_page": 20, "total": 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/delivery/3711066/confirm":
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Potvrđeno"})
		case r.Method == http.MethodPost && r.URL.Path == "/delivery/3711066/cancel":
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Otkazano"})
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

	// 1. Read-only server exposes list_orders and get_order only.
	roSrv := NewServerWithOptions(gw, ServerOptions{EnableWrites: false})
	roCT, roST := mcpsdk.NewInMemoryTransports()
	if _, err := roSrv.Connect(ctx, roST, nil); err != nil {
		t.Fatalf("connect ro server: %v", err)
	}
	roClient := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	roSess, err := roClient.Connect(ctx, roCT, nil)
	if err != nil {
		t.Fatalf("connect ro client: %v", err)
	}
	defer roSess.Close()

	roTools, err := roSess.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	toolSet := map[string]bool{}
	for _, tool := range roTools.Tools {
		toolSet[tool.Name] = true
	}
	if !toolSet["list_orders"] || !toolSet["get_order"] {
		t.Fatalf("read-only server missing list_orders or get_order")
	}
	if toolSet["accept_order"] || toolSet["cancel_order"] {
		t.Fatalf("read-only server must not expose accept_order or cancel_order")
	}

	res, err := roSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_orders", Arguments: map[string]any{"role": "buying"}})
	if err != nil || res.IsError {
		t.Fatalf("list_orders failed: err=%v res=%+v", err, res)
	}
	res, err = roSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_order", Arguments: map[string]any{"order_id": 3711066}})
	if err != nil || res.IsError {
		t.Fatalf("get_order failed: err=%v res=%+v", err, res)
	}

	// 2. Write-enabled server enforces confirm=true and logs audit.jsonl entries.
	rwSrv := NewServerWithOptions(gw, ServerOptions{EnableWrites: true})
	rwCT, rwST := mcpsdk.NewInMemoryTransports()
	if _, err := rwSrv.Connect(ctx, rwST, nil); err != nil {
		t.Fatalf("connect rw server: %v", err)
	}
	rwClient := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	rwSess, err := rwClient.Connect(ctx, rwCT, nil)
	if err != nil {
		t.Fatalf("connect rw client: %v", err)
	}
	defer rwSess.Close()

	// Without confirm=true -> error + denied_confirm audit
	denied, err := rwSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "accept_order", Arguments: map[string]any{"order_id": 3711066}})
	if err == nil && !denied.IsError {
		t.Fatal("expected accept_order without confirm=true to fail")
	}
	denied, err = rwSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cancel_order", Arguments: map[string]any{"order_id": 3711066}})
	if err == nil && !denied.IsError {
		t.Fatal("expected cancel_order without confirm=true to fail")
	}

	// With confirm=true -> success
	okRes, err := rwSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "accept_order", Arguments: map[string]any{"order_id": 3711066, "confirm": true}})
	if err != nil || okRes.IsError {
		t.Fatalf("accept_order with confirm=true failed: err=%v res=%+v", err, okRes)
	}
	okRes, err = rwSess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cancel_order", Arguments: map[string]any{"order_id": 3711066, "reason": "test", "confirm": true}})
	if err != nil || okRes.IsError {
		t.Fatalf("cancel_order with confirm=true failed: err=%v res=%+v", err, okRes)
	}

	f, err := os.Open(filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()
	outcomes := map[string][]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var entry AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &entry); err != nil {
			t.Fatalf("decode audit entry: %v", err)
		}
		outcomes[entry.Tool] = append(outcomes[entry.Tool], entry.Outcome)
	}
	for _, tool := range []string{"accept_order", "cancel_order"} {
		got := outcomes[tool]
		if len(got) != 2 || got[0] != "denied_confirm" || got[1] != "success" {
			t.Fatalf("unexpected audit outcomes for %q: %+v", tool, got)
		}
	}
}

func TestMCPTrackOrderAndListFilters(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-mcp-orders")

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/delivery" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{
					"id": 3711066, "custom_code": "OLX3711066", "tracking_number": "EE648027661BA",
					"tracking_url":  "https://www.posta.ba/pracenje-posiljaka/?prijemniBroj=EE648027661BA",
					"status":        map[string]any{"id": 2, "title": "Poslano"},
					"delivery_type": map[string]any{"id": 2, "label": "bhp", "title": "BH Post Express"},
					"status_updates": []map[string]any{
						{"status": 0, "title": "Čekanje", "timestamp": 1796148845},
						{"status": 2, "title": "Poslano", "timestamp": 1796148964},
					},
					"buyer": map[string]any{"username": "kupac"}, "seller": map[string]any{"username": "vujs"},
				},
				{
					"id": 42, "status": map[string]any{"id": 4, "title": "Isporučeno"},
					"delivery_type": map[string]any{"id": 3, "label": "a2b", "title": "A2B"},
					"buyer":         map[string]any{"username": "kupac"}, "seller": map[string]any{"username": "vujs"},
				},
			},
			"meta": map[string]any{"current_page": 1, "last_page": 1, "per_page": 20, "total": 2},
		})
	}))
	defer api.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{BaseURL: api.URL, CacheDir: t.TempDir(), NoCache: true, RPS: 100, Concurrency: 4})
	ctx := context.Background()
	srv := NewServerWithOptions(gw, ServerOptions{EnableWrites: false})
	ct, st := mcpsdk.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	tools, err := sess.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "track_order" {
			found = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatalf("track_order must be read-only: %+v", tool.Annotations)
			}
		}
	}
	if !found {
		t.Fatal("track_order missing from the read-only server")
	}

	call := func(name string, args map[string]any) (*mcpsdk.CallToolResult, map[string]any) {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var body map[string]any
		if res.StructuredContent != nil {
			b, _ := json.Marshal(res.StructuredContent)
			_ = json.Unmarshal(b, &body)
		}
		return res, body
	}

	res, body := call("list_orders", map[string]any{"state": "finished", "courier": "a2b"})
	if res.IsError {
		t.Fatalf("list_orders filtered failed: %+v", res)
	}
	orders, _ := body["orders"].([]any)
	if len(orders) != 1 || body["filters"] == nil {
		t.Fatalf("unexpected filtered body: %+v", body)
	}
	if res, _ := call("list_orders", map[string]any{"payment": "paypal"}); !res.IsError {
		t.Fatal("expected invalid payment to be a tool error")
	}

	res, body = call("track_order", map[string]any{"order_id": 3711066})
	if res.IsError || body["stage"] != "in_transit" || body["source"] != "pik_order" {
		t.Fatalf("track_order: %+v / %+v", res, body)
	}
	if ms, _ := body["milestones"].([]any); len(ms) != 2 {
		t.Fatalf("milestones: %+v", body["milestones"])
	}
	if res, _ := call("track_order", map[string]any{"order_id": 0}); !res.IsError {
		t.Fatal("expected order_id 0 to fail")
	}
	res, _ = call("track_order", map[string]any{"order_id": 777})
	if !res.IsError {
		t.Fatal("expected unknown order to fail")
	}
	b, _ := json.Marshal(res.Content)
	if !strings.Contains(string(b), "not found") {
		t.Fatalf("unknown order error should say not found: %s", b)
	}
}
