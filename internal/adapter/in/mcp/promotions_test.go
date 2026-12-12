package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestMCPListPromotions(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-mcp-promo")

	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok-mcp-promo" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user/sponsores/finished":
			_, _ = w.Write([]byte(`{"data":[{"id":5,"listing":{"id":42,"title":"Bicikl"},"type":1,"days":3,"price":4,"sponsored_until":1796148964}],
				"meta":{"current_page":1,"last_page":1,"per_page":15,"total":1}}`))
		case "/user/sponsores":
			_, _ = w.Write([]byte(`{"data":[],"meta":{"current_page":1,"last_page":1,"per_page":15,"total":0}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{BaseURL: api.URL, CacheDir: t.TempDir(), NoCache: true, RPS: 100, Concurrency: 4})
	ctx := context.Background()
	srv := NewServerWithOptions(gw, ServerOptions{EnableWrites: false})
	ct, st := mcpsdk.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect server: %v", err)
	}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	defer sess.Close()

	call := func(args map[string]any) (*mcpsdk.CallToolResult, error) {
		return sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_promotions", Arguments: args})
	}

	res, err := call(map[string]any{"state": "finished"})
	if err != nil || res.IsError {
		t.Fatalf("list_promotions failed: err=%v res=%+v", err, res)
	}
	var page domain.PromotionsPage
	if err := json.Unmarshal([]byte(assertToolText(t, res)), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.State != "finished" || len(page.Promotions) != 1 || *page.Promotions[0].ListingID != 42 || *page.Promotions[0].Tier != 1 {
		t.Fatalf("unexpected page: %+v", page)
	}
	if page.Promotions[0].EndsAt != "2026-12-01T18:16:04Z" {
		t.Fatalf("ends_at = %q", page.Promotions[0].EndsAt)
	}

	res, err = call(map[string]any{})
	if err != nil || res.IsError {
		t.Fatalf("default active failed: err=%v res=%+v", err, res)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(assertToolText(t, res)), &raw); err != nil {
		t.Fatal(err)
	}
	if promos, ok := raw["promotions"].([]any); !ok || len(promos) != 0 || raw["state"] != "active" || raw["total"] != float64(0) {
		t.Fatalf("empty active page must encode promotions as [] and total 0: %v", raw)
	}

	before := hits.Load()
	for _, args := range []map[string]any{{"state": "all"}, {"page": 10001}, {"page": -2}} {
		res, err := call(args)
		if err == nil && !res.IsError {
			t.Fatalf("args %v must fail", args)
		}
	}
	if hits.Load() != before {
		t.Fatal("invalid args must fail before any HTTP call")
	}
}
