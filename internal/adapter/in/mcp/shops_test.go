package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func connectShopsTestServer(t *testing.T, handler http.HandlerFunc) *mcpsdk.ClientSession {
	t.Helper()
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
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
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestMCPSearchShops(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "")
	var gotQuery string
	sess := connectShopsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/shops/search" {
			gotQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]any{
				"current_page": 1, "last_page": 1, "per_page": 40, "total": 1,
				"data": []map[string]any{{
					"id": 5, "username": "AlatiShop", "avatar": "https://example.com/a.png", "cover_image": "https://example.com/c.png",
					"listings": 12, "package_id": 3, "package_name": "Platinum",
					"medals": []map[string]any{{"type": "verification", "text": "Verifikovan"}, {"type": "years", "text": "4 godine", "value": 4}},
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	ctx := context.Background()

	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]*mcpsdk.Tool{}
	for _, tool := range tools.Tools {
		found[tool.Name] = tool
	}
	for _, name := range []string{"search_shops", "reveal_listing_phone"} {
		tool, ok := found[name]
		if !ok {
			t.Fatalf("%s not registered by default", name)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatalf("%s should be read-only", name)
		}
	}

	res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_shops", Arguments: map[string]any{"query": "alati", "city": "77"}})
	if err != nil || res.IsError {
		t.Fatalf("search_shops failed: err=%v res=%+v", err, res)
	}
	if !strings.Contains(gotQuery, "q=alati") || !strings.Contains(gotQuery, "city_id=77") {
		t.Fatalf("query = %q", gotQuery)
	}
	text := assertToolText(t, res)
	var page domain.ShopsPage
	if err := json.Unmarshal([]byte(text), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Shops) != 1 || page.Shops[0].Username != "AlatiShop" || page.Shops[0].YearsOnPik == nil || *page.Shops[0].YearsOnPik != 4 {
		t.Fatalf("page = %+v", page)
	}
	if strings.Contains(text, "example.com") {
		t.Fatalf("compact output should drop image URLs: %s", text)
	}

	res, err = sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_shops", Arguments: map[string]any{"query": "alati", "full": true}})
	if err != nil || res.IsError || !strings.Contains(assertToolText(t, res), "https://example.com/a.png") {
		t.Fatalf("full output should keep image URLs: err=%v res=%+v", err, res)
	}

	res, err = sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_shops", Arguments: map[string]any{"city": "77"}})
	if err != nil || !res.IsError {
		t.Fatalf("city without query should fail: err=%v res=%+v", err, res)
	}
}

func TestMCPRevealListingPhone(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "test-token")
	var phoneCalls int
	sess := connectShopsTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/listings/123":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 123, "user": map[string]any{
				"id": 42, "username": "prodavac", "phone_verified": true,
				"settings": map[string]any{"privacy": map[string]any{"allow_view_phone": true}},
			}})
		case "/listings/124":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 124, "user": map[string]any{
				"id": 43, "username": "skriveni",
				"settings": map[string]any{"privacy": map[string]any{"allow_view_phone": false}},
			}})
		case "/users/prodavac/phone":
			phoneCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"phone": "061 000 000"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()

	res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "reveal_listing_phone", Arguments: map[string]any{"id_or_url": "https://olx.ba/artikal/123"}})
	if err != nil || res.IsError {
		t.Fatalf("reveal failed: err=%v res=%+v", err, res)
	}
	var got domain.ListingPhone
	if err := json.Unmarshal([]byte(assertToolText(t, res)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.PhoneStatusAvailable || got.Phone != "061 000 000" || got.SellerUsername != "prodavac" || phoneCalls != 1 {
		t.Fatalf("got %+v calls=%d", got, phoneCalls)
	}

	res, err = sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "reveal_listing_phone", Arguments: map[string]any{"listing_id": 124}})
	if err != nil || res.IsError {
		t.Fatalf("hidden reveal failed: err=%v res=%+v", err, res)
	}
	if !strings.Contains(assertToolText(t, res), `"status":"hidden"`) || phoneCalls != 1 {
		t.Fatalf("hidden phone should not call the phone route: %s calls=%d", assertToolText(t, res), phoneCalls)
	}

	for _, args := range []map[string]any{{}, {"listing_id": -1}, {"id_or_url": "not-a-listing"}} {
		res, err = sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "reveal_listing_phone", Arguments: args})
		if err != nil || !res.IsError {
			t.Fatalf("%v should fail: err=%v res=%+v", args, err, res)
		}
	}
	if phoneCalls != 1 {
		t.Fatalf("invalid input reached the API: %d", phoneCalls)
	}
}
