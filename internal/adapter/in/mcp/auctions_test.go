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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestMCPAuctionsGatingConfirmStateAndAudit(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)
	t.Setenv("PIK_TOKEN", "tok-mcp-auctions")
	prev := auctionNow
	auctionNow = func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { auctionNow = prev })

	var bids atomic.Int32
	var lastAuctionsQuery atomic.Value
	var badBid atomic.Value
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auctions":
			lastAuctionsQuery.Store(r.URL.RawQuery)
			_, _ = io.WriteString(w, `{"data":[{"id":55,"auction":{"current_bid":120}}]}`)
		case r.URL.Path == "/listings/58" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":58,"auction":{"current_bid":120,"ends_at":"2026-12-18T09:00:00Z"}}`)
		case r.URL.Path == "/listings/58/bids" && r.Method == http.MethodPost:
			bids.Add(1)
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		case r.URL.Path == "/listings/55" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":55,"auction":{"current_bid":120,"min_next_bid":125,"ends_at":"2026-12-18T09:00:00Z"}}`)
		case r.URL.Path == "/listings/56" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":56,"auction":{"current_bid":120,"status":"Završena"}}`)
		case r.URL.Path == "/listings/57" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":57,"title":"Plain listing","price":300}`)
		case r.URL.Path == "/listings/55/bids" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"data":[]}`)
		case r.URL.Path == "/user/bids":
			_, _ = io.WriteString(w, `{"data":[]}`)
		case r.Method == http.MethodPost:
			bids.Add(1)
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/listings/55/bids" || json.Unmarshal(raw, &body) != nil || body["amount"] != 125.0 || len(body) != 1 {
				badBid.Store(r.URL.Path + " " + string(raw))
			}
			_, _ = io.WriteString(w, `{"message":"OK"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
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
	for _, r := range []string{"list_auctions", "get_auction", "list_my_bids"} {
		if names[r] == nil || names[r].Annotations == nil || !names[r].Annotations.ReadOnlyHint {
			t.Fatalf("read-only server must expose %s as read-only", r)
		}
	}
	if names["place_bid"] != nil {
		t.Fatal("read-only server must not expose place_bid")
	}
	ok := func(sess *mcpsdk.ClientSession, name string, args map[string]any) bool {
		t.Helper()
		r, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		return err == nil && !r.IsError
	}
	if !ok(ro, "list_auctions", map[string]any{"page": 1}) || !ok(ro, "list_my_bids", map[string]any{}) {
		t.Fatal("read tools failed")
	}
	if !ok(ro, "list_auctions", map[string]any{"has_bids": false, "buy_now": true}) {
		t.Fatal("list_auctions with filters failed")
	}
	if q, _ := lastAuctionsQuery.Load().(string); !strings.Contains(q, "has_bids=0") || !strings.Contains(q, "buy_now=1") {
		t.Fatalf("list_auctions filters not passed through: %q", q)
	}
	if !ok(ro, "get_auction", map[string]any{"id_or_url": "https://olx.ba/artikal/55"}) {
		t.Fatal("get_auction by URL failed")
	}
	if ok(ro, "get_auction", map[string]any{}) {
		t.Fatal("get_auction without an ID must fail")
	}

	rw := connectOffersTestServer(t, gw, true)
	tools, err = rw.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools rw: %v", err)
	}
	var place *mcpsdk.Tool
	for _, tool := range tools.Tools {
		if tool.Name == "place_bid" {
			place = tool
		}
	}
	if place == nil || place.Annotations == nil || place.Annotations.ReadOnlyHint {
		t.Fatalf("write server must expose place_bid as a write tool: %+v", place)
	}
	if d := place.Annotations.DestructiveHint; d == nil || !*d || place.Annotations.IdempotentHint {
		t.Fatalf("place_bid must be destructive and not idempotent: %+v", place.Annotations)
	}

	if ok(rw, "place_bid", map[string]any{"listing_id": 55, "amount": 130}) {
		t.Fatal("place_bid without confirm must fail")
	}
	if ok(rw, "place_bid", map[string]any{"listing_id": 55, "amount": -1, "confirm": true}) {
		t.Fatal("place_bid with negative amount must fail")
	}
	if ok(rw, "place_bid", map[string]any{"listing_id": 55, "amount": 121, "confirm": true}) {
		t.Fatal("place_bid below the minimum next bid must fail")
	}
	if ok(rw, "place_bid", map[string]any{"listing_id": 56, "amount": 500, "confirm": true}) {
		t.Fatal("place_bid on an ended auction must fail")
	}
	if ok(rw, "place_bid", map[string]any{"listing_id": 57, "amount": 500, "confirm": true}) {
		t.Fatal("place_bid on a listing not confirmed as an auction must fail")
	}
	if bids.Load() != 0 {
		t.Fatalf("refused bids must not reach the API, got %d", bids.Load())
	}
	if !ok(rw, "place_bid", map[string]any{"listing_id": 55, "amount": 125, "confirm": true}) {
		t.Fatal("place_bid with confirm=true at the minimum failed")
	}
	if bids.Load() != 1 {
		t.Fatalf("want 1 bid, got %d", bids.Load())
	}
	if v := badBid.Load(); v != nil {
		t.Fatalf("bid sent with wrong path or body: %v", v)
	}
	r, err := rw.CallTool(ctx, &mcpsdk.CallToolParams{Name: "place_bid", Arguments: map[string]any{"listing_id": 58, "amount": 130, "confirm": true}})
	if err != nil || !r.IsError || !strings.Contains(toolText(r), "outcome is unknown") {
		t.Fatalf("a dropped bid request must report an unknown outcome: %v %+v", err, r)
	}

	f, err := os.Open(filepath.Join(cfgDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit.jsonl: %v", err)
	}
	defer f.Close()
	var outcomes []string
	var amounts []float64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("decode audit: %v", err)
		}
		if e.Tool != "place_bid" {
			continue
		}
		if e.Target == "" || e.ListingID == 0 {
			t.Fatalf("audit entry must name the listing: %+v", e)
		}
		outcomes = append(outcomes, e.Outcome)
		if e.DryRunTotal != nil {
			amounts = append(amounts, *e.DryRunTotal)
		}
	}
	want := []string{"denied_confirm", "error", "denied_state", "denied_state", "denied_state", "success", "unknown"}
	if len(amounts) != len(want) || amounts[0] != 130 || amounts[5] != 125 {
		t.Fatalf("audit must record each bid amount: %v", amounts)
	}
	if len(outcomes) != len(want) {
		t.Fatalf("audit outcomes = %v, want %v", outcomes, want)
	}
	for i := range want {
		if outcomes[i] != want[i] {
			t.Fatalf("audit outcomes = %v, want %v", outcomes, want)
		}
	}
}

func toolText(r *mcpsdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
