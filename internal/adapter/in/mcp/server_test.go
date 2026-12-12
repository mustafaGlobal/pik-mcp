package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestSearchArgsToQuery(t *testing.T) {
	q := searchArgs{}.toQuery()
	if q.CategoryID != nil || q.PriceFrom != nil || q.CityID != nil {
		t.Errorf("zero args must map to nil filters: %+v", q)
	}

	q = searchArgs{
		Keyword:     "audi a4",
		CategoryID:  18,
		BrandID:     7,
		PriceTo:     15000,
		CantonID:    9,
		State:       "used",
		ListingType: "sell",
		SortBy:      "renewed_at",
		SortOrder:   "desc",
		PerPage:     30,
		Page:        3,
	}.toQuery()

	if q.Keyword != "audi a4" || q.Page != 3 {
		t.Errorf("keyword/page not mapped: %+v", q)
	}
	if q.CategoryID == nil || *q.CategoryID != 18 {
		t.Errorf("category = %v", q.CategoryID)
	}
	if q.BrandID == nil || *q.BrandID != 7 {
		t.Errorf("brand = %v", q.BrandID)
	}
	if q.PriceTo == nil || *q.PriceTo != 15000 {
		t.Errorf("price to = %v", q.PriceTo)
	}
	if q.CantonID == nil || *q.CantonID != 9 {
		t.Errorf("canton = %v", q.CantonID)
	}
	if q.State != "used" || q.ListingType != "sell" {
		t.Errorf("state/listing type = %q/%q", q.State, q.ListingType)
	}
	if q.SortBy != "renewed_at" || q.SortOrder != "desc" {
		t.Errorf("sort = %q/%q", q.SortBy, q.SortOrder)
	}
	if q.PerPage != 30 {
		t.Errorf("per page = %d", q.PerPage)
	}
	// Unset fields stay nil.
	if q.ModelID != nil || q.PriceFrom != nil || q.CityID != nil {
		t.Errorf("unset fields must stay nil: %+v", q)
	}
}

type stubGateway struct {
	result domain.SearchResult
	attrs  []domain.CategoryAttribute
	detail domain.ListingDetail
}

func (s *stubGateway) SearchAds(context.Context, domain.SearchQuery) (domain.SearchResult, error) {
	return s.result, nil
}
func (s *stubGateway) Listing(context.Context, int) (domain.ListingDetail, error) {
	return s.detail, nil
}
func (s *stubGateway) Categories(context.Context) ([]domain.Category, error) { return nil, nil }
func (s *stubGateway) CategoryAttributes(context.Context, int) ([]domain.CategoryAttribute, error) {
	return s.attrs, nil
}
func (s *stubGateway) Locations(context.Context) ([]domain.Country, error) { return nil, nil }
func (s *stubGateway) Cities(context.Context, int) ([]domain.City, error)  { return nil, nil }
func (s *stubGateway) Brands(context.Context, int) ([]domain.Brand, domain.BrandMeta, error) {
	return nil, domain.BrandMeta{}, nil
}
func (s *stubGateway) Models(context.Context, int, int) ([]domain.Model, error) { return nil, nil }

func TestRunMCPSearchAvailabilityAndValidation(t *testing.T) {
	gw := &stubGateway{
		attrs: []domain.CategoryAttribute{
			{ID: 7, Type: "enum", Name: "gorivo", DisplayName: "Gorivo", Options: []string{"Dizel", "Benzin"}},
		},
		result: domain.SearchResult{
			Ads: []domain.Ad{
				{ID: 1, Title: "available", Price: 1000, Available: true, Status: "active"},
				{ID: 2, Title: "sold", Price: 900, Available: false, Status: "sold"},
			},
			Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 40},
		},
	}
	doc, err := runMCPSearch(context.Background(), gw, searchArgs{CategoryID: 18, Attributes: "gorivo:benzin"})
	if err != nil {
		t.Fatalf("runMCPSearch: %v", err)
	}
	if doc.SchemaVersion != domain.SchemaVersion {
		t.Errorf("schema = %d", doc.SchemaVersion)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != 1 {
		t.Errorf("available-only items = %+v", doc.Items)
	}
	if doc.Meta.Total != 2 {
		t.Errorf("meta = %+v", doc.Meta)
	}

	_, err = runMCPSearch(context.Background(), gw, searchArgs{CategoryID: 18, Attributes: "gorivo:nuklearno"})
	if err == nil || !strings.Contains(err.Error(), "Dizel") {
		t.Errorf("unknown value error = %v", err)
	}
	_, err = runMCPSearch(context.Background(), gw, searchArgs{Attributes: "gorivo:benzin"})
	if err == nil {
		t.Error("attributes without category must fail")
	}
}

func TestRunMCPSearchAllPagesDedupe(t *testing.T) {
	gw := &stubGateway{
		attrs: nil,
		result: domain.SearchResult{
			Ads:  []domain.Ad{{ID: 1, Title: "one", Price: 1000, Available: true, Status: "active"}},
			Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 40},
		},
	}
	// all_pages must respect the API's last_page and not loop forever.
	doc, err := runMCPSearch(context.Background(), gw, searchArgs{AllPages: true, MaxPages: 5})
	if err != nil {
		t.Fatalf("runMCPSearch: %v", err)
	}
	if len(doc.Items) != 1 {
		t.Errorf("items = %+v", doc.Items)
	}
}

type realEstateStubGateway struct {
	stubGateway
	details map[int]domain.ListingDetail
}

func (g *realEstateStubGateway) Locations(context.Context) ([]domain.Country, error) {
	return []domain.Country{{ID: 1, Cantons: []domain.Canton{{ID: 3, Name: "Tuzla"}}}}, nil
}

func (g *realEstateStubGateway) Cities(context.Context, int) ([]domain.City, error) {
	return []domain.City{
		{ID: 120, Name: "Tuzla", CantonID: 3},
		{ID: 121, Name: "Lukavac", CantonID: 3},
	}, nil
}

func (g *realEstateStubGateway) Listing(_ context.Context, id int) (domain.ListingDetail, error) {
	if d, ok := g.details[id]; ok {
		return d, nil
	}
	return g.stubGateway.Listing(context.Background(), id)
}

func TestMCPRealEstateSearchDealsAndSimilar(t *testing.T) {
	gw := &realEstateStubGateway{
		stubGateway: stubGateway{
			result: domain.SearchResult{
				Ads: []domain.Ad{
					{ID: 1, Title: "Stan Tuzla 80 m2", CategoryID: 23, CityID: 120, UserID: 10, Price: 160000, Available: false, Status: "active"},
					{ID: 2, Title: "Agencija Tuzla 80m2", CategoryID: 23, CityID: 120, UserID: 99, Price: 162000, Available: false, Status: "active"},
					{ID: 3, Title: "Stan Tuzla 60 m2", CategoryID: 23, CityID: 120, UserID: 11, Price: 180000, Available: false, Status: "active"},
					{ID: 4, Title: "Stan Tuzla 50 m2", CategoryID: 23, CityID: 120, UserID: 12, Price: 160000, Available: false, Status: "active"},
					{ID: 5, Title: "Stan Po dogovoru 50 m2", CategoryID: 23, CityID: 120, UserID: 13, Price: 0, Available: false, Status: "active"},
					{ID: 6, Title: "Stan Lukavac 70 m2", CategoryID: 23, CityID: 120, UserID: 14, Price: 110000, Available: false, Status: "active"},
					{ID: 7, Title: "Kupujem stan Tuzla 70 m2", CategoryID: 23, CityID: 120, UserID: 15, Price: 140000, Available: false, Status: "active"},
					{ID: 8, Title: "Prodat stan Tuzla 70 m2", CategoryID: 23, CityID: 120, UserID: 16, Price: 110000, Available: false, Status: "sold"},
				},
				Meta: domain.SearchMeta{Total: 8, LastPage: 1, CurrentPage: 1, PerPage: 40},
			},
		},
		details: map[int]domain.ListingDetail{
			1: {ID: 1, Title: "Stan Tuzla 80 m2", CategoryID: 23, Available: false, Status: "active", Price: 160000, Attributes: []domain.Attribute{{Code: "kvadrata", Type: "number", Value: float64(80)}}},
			3: {ID: 3, Title: "Stan Tuzla 60 m2", CategoryID: 23, Available: false, Status: "active", Price: 180000, Attributes: []domain.Attribute{{Code: "kvadrata", Type: "number", Value: float64(60)}}},
			4: {ID: 4, Title: "Stan Tuzla 50 m2", CategoryID: 23, Available: false, Status: "active", Price: 160000, Attributes: []domain.Attribute{{Code: "kvadrata", Type: "number", Value: float64(50)}}},
			8: {ID: 8, Title: "Prodat stan Tuzla 70 m2", CategoryID: 23, Available: false, Status: "sold", Price: 110000},
		},
	}

	// Ensure MCP server registers all tools cleanly without schema cycle panics.
	srv := NewServer(gw)
	if srv == nil {
		t.Fatal("NewServer returned nil")
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID:        23,
		CityID:            120,
		HasPrice:          true,
		StrictCity:        true,
		ExcludeNoise:      true,
		DedupeCrossSeller: true,
		SortBy:            "price_per_m2",
	})
	if err != nil {
		t.Fatalf("runMCPSearch: %v", err)
	}
	if len(doc.Items) != 3 || doc.Items[0].ID != 1 {
		t.Fatalf("unexpected search items: %+v", doc.Items)
	}

	dealsDoc, err := runMCPDeals(context.Background(), gw, dealsArgs{
		CategoryID:        23,
		CityID:            120,
		StrictCity:        true,
		DedupeCrossSeller: true,
		MinDiscount:       20,
		MaxCandidates:     10,
	})
	if err != nil {
		t.Fatalf("runMCPDeals: %v", err)
	}
	if len(dealsDoc.Items) != 1 || dealsDoc.Items[0].ID != 1 || dealsDoc.Items[0].BenchmarkUnit != "KM/m2" {
		t.Fatalf("unexpected find_deals result: %+v", dealsDoc.Items)
	}

	simDoc, err := runMCPSimilar(context.Background(), gw, similarArgs{
		IDOrURL:      "1",
		ExcludeNoise: true,
	})
	if err != nil {
		t.Fatalf("runMCPSimilar: %v", err)
	}
	// Active real estate #2/#3/#4/#5 kept; sold #8 excluded; noise #7 excluded.
	for _, it := range simDoc.Items {
		if it.ID == 8 || it.ID == 7 {
			t.Fatalf("unexpected sold/noise item %d in find_similar results", it.ID)
		}
	}
	if len(simDoc.Items) == 0 {
		t.Fatal("expected active real estate comparable listings in find_similar")
	}
}

func fakePikServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			perPage := r.URL.Query().Get("per_page")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":        555,
						"title":     "Golf 5 1.9 TDI",
						"price":     7500,
						"available": true,
						"status":    "active",
						"city_id":   120,
						"images":    []string{"https://img.example/555.jpg"},
					},
				},
				"meta": map[string]any{
					"total":        1,
					"last_page":    1,
					"current_page": 1,
					"per_page":     map[string]int{"20": 20, "40": 40}[perPage],
				},
			})
		case "/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":   1,
						"name": "Vozila",
						"sub_categories": []map[string]any{
							{
								"id":   18,
								"name": "Automobili",
								"sub_categories": []map[string]any{
									{"id": 180, "name": "Oldtimeri"},
								},
							},
						},
					},
				},
			})
		case "/categories/suggest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 18, "name": "Automobili", "count": 900, "parent_categories": []string{"Vozila"}},
				},
			})
		case "/categories/find":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 18, "name": "Automobili", "path": "Vozila > Automobili"},
			})
		case "/categories/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 18, "name": "Automobili", "parent_id": 1, "show_price": true},
				},
			})
		case "/category/18":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"id": 18, "name": "Automobili", "show_price": true, "show_brand": true, "listing_fee": 70,
				},
			})
		case "/cities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":   1,
						"name": "BiH",
						"cantons": []map[string]any{
							{
								"id":   3,
								"name": "Tuzlanski kanton",
								"cities": []map[string]any{
									{"id": 120, "name": "Tuzla", "canton_id": 3, "location": map[string]string{"lat": "44.5", "lon": "18.6"}},
								},
							},
						},
					},
				},
			})
		case "/cities/120":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 120, "name": "Tuzla", "zip_code": 75000, "lat": "44.5", "lon": "18.6", "canton_id": 3,
			})
		case "/countries":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 49, "name": "Bosna i Hercegovina", "code": "BA"},
				},
			})
		case "/country-states":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":   1,
						"name": "BiH",
						"cantons": []map[string]any{
							{"id": 3, "name": "Tuzlanski kanton"},
						},
					},
				},
			})
		case "/cantons/3/cities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 120, "name": "Tuzla", "canton_id": 3},
				},
			})
		case "/users/testshop/listings":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 888, "title": "Shop Item", "price": 500, "available": false, "status": "active", "city_id": 120},
				},
				"meta": map[string]any{"total": 1, "last_page": 1, "current_page": 1, "per_page": 20},
			})
		case "/listings/555":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 555, "title": "Golf 5 1.9 TDI", "slug": "golf-5-555", "price": 7500,
				"available": true, "status": "active",
				"images": []string{"https://img.example/555.jpg"},
				"user": map[string]any{
					"id": 10, "username": "seller1", "type": "shop",
					"medals": []map[string]any{{"type": "badge", "text": "Verified"}},
				},
			})
		case "/listings/404":
			w.WriteHeader(http.StatusNotFound)
		case "/listings/403":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func assertToolText(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("expected non-empty CallToolResult.Content")
	}
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestMCPServerProtocolAndAnnotations(t *testing.T) {
	api := fakePikServer()
	defer api.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{
		BaseURL:     api.URL,
		NoCache:     true,
		RPS:         100,
		Concurrency: 4,
		MaxRetries:  0,
	})
	srv := NewServer(gw)

	ctx := context.Background()
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	initRes := cs.InitializeResult()
	if initRes == nil || !strings.Contains(initRes.Instructions, "KM") {
		t.Fatalf("expected server instructions mentioning KM, got %+v", initRes)
	}

	toolsRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(toolsRes.Tools) != 45 {
		t.Fatalf("expected 45 default tools (38 read-only + 7 watch tools), got %d", len(toolsRes.Tools))
	}
	for _, tool := range toolsRes.Tools {
		if len(tool.Description) <= 20 {
			t.Errorf("tool %s description too short: %q", tool.Name, tool.Description)
		}
		if tool.Title == "" {
			t.Errorf("tool %s missing Title", tool.Name)
		}
		if tool.Annotations == nil {
			t.Fatalf("tool %s missing Annotations", tool.Name)
		}
		switch tool.Name {
		case "watch_list", "watch_history":
			if !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
				t.Errorf("%s expected ReadOnlyHint+IdempotentHint: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("%s expected DestructiveHint=false: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
				t.Errorf("%s expected OpenWorldHint=false: %+v", tool.Name, tool.Annotations)
			}
		case "watch_add":
			if tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
				t.Errorf("watch_add expected ReadOnlyHint=false, IdempotentHint=false: %+v", tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("watch_add expected DestructiveHint=false: %+v", tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
				t.Errorf("watch_add expected OpenWorldHint=false: %+v", tool.Annotations)
			}
		case "watch_run":
			if tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
				t.Errorf("watch_run expected ReadOnlyHint=false, IdempotentHint=false: %+v", tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("watch_run expected DestructiveHint=false: %+v", tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
				t.Errorf("watch_run expected OpenWorldHint=true: %+v", tool.Annotations)
			}
		case "watch_update":
			if tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
				t.Errorf("watch_update expected ReadOnlyHint=false, IdempotentHint=true: %+v", tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("watch_update expected DestructiveHint=false: %+v", tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
				t.Errorf("watch_update expected OpenWorldHint=false: %+v", tool.Annotations)
			}
		case "watch_remove", "watch_prune":
			if tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
				t.Errorf("%s expected ReadOnlyHint=false, IdempotentHint=true: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Errorf("%s expected DestructiveHint=true: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
				t.Errorf("%s expected OpenWorldHint=false: %+v", tool.Name, tool.Annotations)
			}
		default:
			if !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
				t.Errorf("tool %s expected read-only + idempotent annotations: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("tool %s expected DestructiveHint=false: %+v", tool.Name, tool.Annotations)
			}
			if tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
				t.Errorf("tool %s expected OpenWorldHint=true: %+v", tool.Name, tool.Annotations)
			}
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Errorf("tool %s inputSchema must be object, got %#v", tool.Name, tool.InputSchema)
		}
	}

	searchRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "search_listings",
		Arguments: map[string]any{"keyword": "golf"},
	})
	if err != nil {
		t.Fatalf("CallTool search_listings: %v", err)
	}
	if searchRes.IsError {
		t.Fatalf("search_listings returned error: %s", assertToolText(t, searchRes))
	}
	var doc domain.SearchDocument
	if err := json.Unmarshal([]byte(assertToolText(t, searchRes)), &doc); err != nil {
		t.Fatalf("decode search_listings output: %v", err)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != 555 || doc.Items[0].City == nil || doc.Items[0].City.Name != "Tuzla" {
		t.Fatalf("unexpected search document: %+v", doc)
	}
	if doc.Meta.PerPage != 20 {
		t.Fatalf("expected MCP default per_page=20, got %d", doc.Meta.PerPage)
	}
	var rawSearch map[string]any
	if err := json.Unmarshal([]byte(assertToolText(t, searchRes)), &rawSearch); err != nil {
		t.Fatalf("decode raw search: %v", err)
	}
	rawItem := rawSearch["items"].([]any)[0].(map[string]any)
	if _, has := rawItem["images"]; has {
		t.Errorf("expected compact search_listings to omit images by default")
	}

	// fields projection on search_listings
	projRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "search_listings",
		Arguments: map[string]any{"keyword": "golf", "fields": []string{"id", "title", "price.amount"}},
	})
	if err != nil || projRes.IsError {
		t.Fatalf("CallTool search_listings fields: err=%v res=%+v", err, projRes)
	}
	var projDoc map[string]any
	_ = json.Unmarshal([]byte(assertToolText(t, projRes)), &projDoc)
	pi := projDoc["items"].([]any)[0].(map[string]any)
	if len(pi) != 3 || pi["title"] != "Golf 5 1.9 TDI" {
		t.Fatalf("unexpected projected search item: %v", pi)
	}

	// get_listing compact vs full
	detailCompact, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "get_listing",
		Arguments: map[string]any{"id": 555},
	})
	if err != nil || detailCompact.IsError {
		t.Fatalf("get_listing compact: err=%v res=%+v", err, detailCompact)
	}
	var dMap map[string]any
	_ = json.Unmarshal([]byte(assertToolText(t, detailCompact)), &dMap)
	if _, has := dMap["slug"]; has {
		t.Errorf("expected compact get_listing to omit slug")
	}
	if _, has := dMap["seller"].(map[string]any)["medals"]; has {
		t.Errorf("expected compact get_listing to omit seller.medals")
	}

	detailFull, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "get_listing",
		Arguments: map[string]any{"id": 555, "full": true},
	})
	if err != nil || detailFull.IsError {
		t.Fatalf("get_listing full: err=%v res=%+v", err, detailFull)
	}
	var dFull domain.DetailDoc
	_ = json.Unmarshal([]byte(assertToolText(t, detailFull)), &dFull)
	if dFull.Slug != "golf-5-555" || len(dFull.Seller.Medals) != 1 {
		t.Fatalf("expected full get_listing to keep slug and medals: %+v", dFull)
	}

	// list_categories default max_depth=1 vs max_depth=0 vs parent_id
	catsDefault, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_categories", Arguments: map[string]any{}})
	if err != nil || catsDefault.IsError {
		t.Fatalf("list_categories default: err=%v res=%+v", err, catsDefault)
	}
	var catsResp struct {
		Categories []domain.Category `json:"categories"`
		Count      int               `json:"count"`
	}
	if err := json.Unmarshal([]byte(assertToolText(t, catsDefault)), &catsResp); err != nil {
		t.Fatalf("unmarshal list_categories default: %v", err)
	}
	if catsResp.Count != 1 || len(catsResp.Categories) != 1 || len(catsResp.Categories[0].SubCategories) != 1 || len(catsResp.Categories[0].SubCategories[0].SubCategories) != 0 {
		t.Fatalf("expected default max_depth=1 pruning: %+v", catsResp)
	}

	catsParent, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "list_categories",
		Arguments: map[string]any{"parent_id": 1},
	})
	if err != nil || catsParent.IsError {
		t.Fatalf("list_categories parent_id: err=%v res=%+v", err, catsParent)
	}
	var childResp struct {
		Categories []domain.CategoryDetail `json:"categories"`
		Count      int                     `json:"count"`
	}
	if err := json.Unmarshal([]byte(assertToolText(t, catsParent)), &childResp); err != nil {
		t.Fatalf("unmarshal list_categories parent_id: %v", err)
	}
	if childResp.Count != 1 || len(childResp.Categories) != 1 || childResp.Categories[0].ID != 18 {
		t.Fatalf("expected child from /categories/1: %+v", childResp)
	}

	// Discovery tools: suggest_category, find_category, get_category, list_countries, list_cities, get_city, list_user_listings
	suggRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "suggest_category", Arguments: map[string]any{"keyword": "audi"}})
	if err != nil || suggRes.IsError || !strings.Contains(assertToolText(t, suggRes), "Automobili") {
		t.Fatalf("suggest_category failed: err=%v res=%+v", err, suggRes)
	}
	findRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "find_category", Arguments: map[string]any{"name": "automobili"}})
	if err != nil || findRes.IsError {
		t.Fatalf("find_category failed: err=%v res=%+v", err, findRes)
	}
	var findResp struct {
		Categories []domain.CategoryMatch `json:"categories"`
		Count      int                    `json:"count"`
	}
	if err := json.Unmarshal([]byte(assertToolText(t, findRes)), &findResp); err != nil || findResp.Count != 1 || len(findResp.Categories) != 1 || findResp.Categories[0].Path != "Vozila > Automobili" {
		t.Fatalf("find_category unexpected resp=%+v err=%v", findResp, err)
	}
	catRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_category", Arguments: map[string]any{"category_id": 18}})
	if err != nil || catRes.IsError || !strings.Contains(assertToolText(t, catRes), `"listing_fee":70`) {
		t.Fatalf("get_category failed: err=%v res=%+v", err, catRes)
	}
	coRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_countries", Arguments: map[string]any{}})
	if err != nil || coRes.IsError || !strings.Contains(assertToolText(t, coRes), `"code":"BA"`) {
		t.Fatalf("list_countries failed: err=%v res=%+v", err, coRes)
	}
	citiesAllRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_cities", Arguments: map[string]any{}})
	if err != nil || citiesAllRes.IsError {
		t.Fatalf("list_cities all failed: err=%v res=%+v", err, citiesAllRes)
	}
	if txt := assertToolText(t, citiesAllRes); !strings.Contains(txt, "Tuzla") || strings.Contains(txt, "44.5") {
		t.Fatalf("expected compact all-cities without coordinates, got %s", txt)
	}
	cityRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_city", Arguments: map[string]any{"city_id": 120}})
	if err != nil || cityRes.IsError || !strings.Contains(assertToolText(t, cityRes), "75000") {
		t.Fatalf("get_city failed: err=%v res=%+v", err, cityRes)
	}
	ulRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_user_listings", Arguments: map[string]any{"username": "testshop"}})
	if err != nil || ulRes.IsError || !strings.Contains(assertToolText(t, ulRes), "Shop Item") {
		t.Fatalf("list_user_listings failed: err=%v res=%+v", err, ulRes)
	}

	for _, id := range []int{403, 404} {
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
			Name:      "get_listing",
			Arguments: map[string]any{"id": id},
		})
		if err != nil {
			t.Fatalf("CallTool get_listing(%d): %v", id, err)
		}
		if !res.IsError {
			t.Fatalf("expected IsError for HTTP %d", id)
		}
		msg := assertToolText(t, res)
		if !strings.Contains(msg, "403/404") {
			t.Errorf("expected actionable 403/404 hint, got %q", msg)
		}
	}
}

func TestMCPStdioSubprocess(t *testing.T) {
	api := fakePikServer()
	defer api.Close()

	binPath := filepath.Join(t.TempDir(), "pik")
	build := exec.Command("go", "build", "-o", binPath, "github.com/mustafaGlobal/pik-mcp/cmd/pik")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/pik failed: %v\n%s", err, out)
	}

	t.Run("read_only_default", func(t *testing.T) {
		cmd := exec.Command(binPath, "mcp")
		cmd.Env = append(os.Environ(),
			"PIK_BASE_URL="+api.URL,
			"XDG_CACHE_HOME="+t.TempDir(),
		)

		ctx := context.Background()
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "stdio-smoke", Version: "1.0.0"}, nil)
		cs, err := client.Connect(ctx, &mcpsdk.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatalf("connect stdio subprocess: %v", err)
		}
		defer cs.Close()

		if initRes := cs.InitializeResult(); initRes == nil || initRes.Instructions == "" {
			t.Fatalf("expected non-empty server Instructions in InitializeResult, got %+v", initRes)
		}

		toolsRes, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("stdio ListTools: %v", err)
		}
		if len(toolsRes.Tools) != 45 {
			t.Fatalf("expected 45 tools over stdio, got %d", len(toolsRes.Tools))
		}

		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
			Name:      "search_listings",
			Arguments: map[string]any{"keyword": "golf"},
		})
		if err != nil {
			t.Fatalf("stdio search_listings: %v", err)
		}
		if res.IsError {
			t.Fatalf("stdio search_listings error: %s", assertToolText(t, res))
		}
		var doc domain.SearchDocument
		if err := json.Unmarshal([]byte(assertToolText(t, res)), &doc); err != nil {
			t.Fatalf("decode stdio search_listings: %v", err)
		}
		if len(doc.Items) != 1 || doc.Items[0].ID != 555 {
			t.Fatalf("unexpected stdio search items: %+v", doc.Items)
		}
	})

	t.Run("enable_writes_flag_and_env", func(t *testing.T) {
		writeAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer smoke-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/listings" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{"id": 888, "status": "draft", "title": "Smoke Laptop"},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer writeAPI.Close()

		for _, tc := range []struct {
			name string
			args []string
			env  []string
		}{
			{name: "flag", args: []string{"mcp", "--enable-writes"}},
			{name: "env", args: []string{"mcp"}, env: []string{"PIK_MCP_ENABLE_WRITES=1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cmd := exec.Command(binPath, tc.args...)
				cmd.Env = append(os.Environ(),
					"PIK_BASE_URL="+writeAPI.URL,
					"PIK_TOKEN=smoke-token",
					"PIK_CONFIG_DIR="+t.TempDir(),
					"XDG_CACHE_HOME="+t.TempDir(),
				)
				cmd.Env = append(cmd.Env, tc.env...)

				ctx := context.Background()
				client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "stdio-write-smoke", Version: "1.0.0"}, nil)
				cs, err := client.Connect(ctx, &mcpsdk.CommandTransport{Command: cmd}, nil)
				if err != nil {
					t.Fatalf("connect stdio subprocess (%s): %v", tc.name, err)
				}
				defer cs.Close()

				toolsRes, err := cs.ListTools(ctx, nil)
				if err != nil {
					t.Fatalf("stdio ListTools (%s): %v", tc.name, err)
				}
				if len(toolsRes.Tools) != 77 {
					t.Fatalf("expected 77 tools with writes enabled (%s), got %d", tc.name, len(toolsRes.Tools))
				}

				res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
					Name: "create_listing",
					Arguments: map[string]any{
						"title":       "Smoke Laptop",
						"category_id": 39,
					},
				})
				if err != nil {
					t.Fatalf("stdio create_listing: %v", err)
				}
				if res.IsError {
					t.Fatalf("stdio create_listing returned error: %s", assertToolText(t, res))
				}
				var out domain.ListingMutationResult
				if err := json.Unmarshal([]byte(assertToolText(t, res)), &out); err != nil {
					t.Fatalf("decode create_listing result: %v", err)
				}
				if out.ID != 888 {
					t.Fatalf("expected created ID 888, got %+v", out)
				}
			})
		}
	})
}

func TestMCPElicitationFlow(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("PIK_CONFIG_DIR", cfgDir)

	var validToken atomic.Value
	validToken.Store("tok-v1")

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": 1, "title": "Car", "price": 5000, "available": true, "status": "active"}},
				"meta": map[string]any{"total": 1, "last_page": 1, "current_page": 1, "per_page": 20},
			})
		case "/auth/login":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["username"] != "mustafa" || req["password"] != "secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			tok, _ := validToken.Load().(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": tok,
				"user":  map[string]any{"id": 7, "username": "mustafa", "type": "private"},
			})
		case "/me":
			tok, _ := validToken.Load().(string)
			if r.Header.Get("Authorization") != "Bearer "+tok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user": map[string]any{"id": 7, "username": "mustafa", "type": "private", "credit": 25.0},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{
		BaseURL:     api.URL,
		NoCache:     true,
		RPS:         100,
		Concurrency: 4,
		MaxRetries:  0,
	})
	srv := NewServer(gw)
	ctx := context.Background()

	// 1. Client with elicitation capability: public search must NOT elicit; get_me elicits and persists auth.json (0600).
	var elicitCalls atomic.Int32
	var elicitAction atomic.Value
	elicitAction.Store("accept")

	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "elicit-client", Version: "1.0.0"}, &mcpsdk.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error) {
			elicitCalls.Add(1)
			act, _ := elicitAction.Load().(string)
			if act != "accept" {
				return &mcpsdk.ElicitResult{Action: act}, nil
			}
			return &mcpsdk.ElicitResult{
				Action:  "accept",
				Content: map[string]any{"username": "mustafa", "password": "secret"},
			}, nil
		},
	})
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// Public read-only tool must never elicit.
	sr, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_listings", Arguments: map[string]any{"keyword": "car"}})
	if err != nil || sr.IsError {
		t.Fatalf("search_listings failed: err=%v res=%+v", err, sr)
	}
	if elicitCalls.Load() != 0 {
		t.Fatalf("public search_listings must not trigger elicitation, got %d calls", elicitCalls.Load())
	}

	// Authenticated get_me triggers elicitation once, logs in, writes auth.json (0600), and returns UserProfile.
	meRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("get_me call error: %v", err)
	}
	if meRes.IsError {
		t.Fatalf("get_me with elicitation failed: %s", assertToolText(t, meRes))
	}
	if elicitCalls.Load() != 1 {
		t.Fatalf("expected 1 elicitation call, got %d", elicitCalls.Load())
	}
	var prof domain.UserProfile
	if err := json.Unmarshal([]byte(assertToolText(t, meRes)), &prof); err != nil {
		t.Fatalf("decode UserProfile: %v", err)
	}
	if prof.Username != "mustafa" || prof.Credit == nil || *prof.Credit != 25.0 {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	info, err := os.Stat(filepath.Join(cfgDir, "auth.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected auth.json mode 0600, err=%v info=%v", err, info)
	}

	// Rotate server token -> 401 -> elicitation renewal -> retry succeeds.
	validToken.Store("tok-v2")
	meRes2, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil || meRes2.IsError {
		t.Fatalf("get_me after 401 renewal failed: err=%v res=%+v", err, meRes2)
	}
	if elicitCalls.Load() != 2 {
		t.Fatalf("expected renewal elicitation call (total 2), got %d", elicitCalls.Load())
	}

	// 2. Declined elicitation -> actionable IsError mentioning `pik login`.
	_ = gw.Logout(ctx)
	elicitAction.Store("decline")
	declinedRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool get_me declined: %v", err)
	}
	if !declinedRes.IsError || !strings.Contains(assertToolText(t, declinedRes), "pik login") {
		t.Fatalf("expected IsError with 'pik login' hint, got %+v (%s)", declinedRes, assertToolText(t, declinedRes))
	}

	// 3. PIK_NO_ELICIT=1 skips elicitation even when client supports it.
	t.Setenv("PIK_NO_ELICIT", "1")
	beforeCalls := elicitCalls.Load()
	noElicitRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool get_me PIK_NO_ELICIT: %v", err)
	}
	if elicitCalls.Load() != beforeCalls {
		t.Fatalf("PIK_NO_ELICIT=1 must skip elicitation")
	}
	if !noElicitRes.IsError || !strings.Contains(assertToolText(t, noElicitRes), "pik login") {
		t.Fatalf("expected IsError with 'pik login' hint, got %s", assertToolText(t, noElicitRes))
	}

	// 4. Client without elicitation capability gets clear `pik login` guidance.
	t.Setenv("PIK_NO_ELICIT", "")
	st2, ct2 := mcpsdk.NewInMemoryTransports()
	ss2, err := srv.Connect(ctx, st2, nil)
	if err != nil {
		t.Fatalf("server connect 2: %v", err)
	}
	defer ss2.Close()
	plainClient := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "plain-client", Version: "1.0.0"}, nil)
	cs2, err := plainClient.Connect(ctx, ct2, nil)
	if err != nil {
		t.Fatalf("plain client connect: %v", err)
	}
	defer cs2.Close()
	plainRes, err := cs2.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_me", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool plain client get_me: %v", err)
	}
	if !plainRes.IsError || !strings.Contains(assertToolText(t, plainRes), "pik login") {
		t.Fatalf("expected actionable pik login error for non-eliciting client, got %s", assertToolText(t, plainRes))
	}
}

func TestMCPSuggestListingPrice(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/listings/777":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          777,
				"title":       "ThinkPad T14 Gen 2",
				"category_id": 39,
				"price":       1400,
				"status":      "inactive",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 1, "title": "Lenovo ThinkPad T14 Gen 2", "category_id": 39, "price": 1000, "available": true, "status": "active"},
					{"id": 2, "title": "Lenovo ThinkPad T14 Gen 2", "category_id": 39, "price": 1100, "available": true, "status": "active"},
					{"id": 3, "title": "Lenovo ThinkPad T14 Gen 2", "category_id": 39, "price": 1200, "available": true, "status": "active"},
					{"id": 4, "title": "Lenovo ThinkPad T14 Gen 2", "category_id": 39, "price": 1300, "available": true, "status": "active"},
				},
				"meta": map[string]any{"total": 4, "last_page": 1, "current_page": 1, "per_page": 40},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gw := pik.NewClientWithOptions(port.HTTPOptions{
		BaseURL:     srv.URL,
		NoCache:     true,
		RPS:         100,
		Concurrency: 4,
		MaxRetries:  0,
	})
	mcpSrv := NewServer(gw)
	ctx := context.Background()
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := mcpSrv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "price-test", Version: "1.0.0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "suggest_listing_price",
		Arguments: map[string]any{"id_or_url": "777"},
	})
	if err != nil {
		t.Fatalf("CallTool suggest_listing_price: %v", err)
	}
	if res.IsError {
		t.Fatalf("suggest_listing_price error: %s", assertToolText(t, res))
	}
	var doc domain.PriceSuggestion
	if err := json.Unmarshal([]byte(assertToolText(t, res)), &doc); err != nil {
		t.Fatalf("decode PriceSuggestion: %v", err)
	}
	if doc.SampleSize != 4 || doc.Stats == nil || doc.Stats.Median != 1150 {
		t.Fatalf("unexpected PriceSuggestion: %+v", doc)
	}
	if doc.Comparison == nil || doc.Comparison.Position != "overpriced" {
		t.Fatalf("expected overpriced comparison for 1400 vs 1150, got %+v", doc.Comparison)
	}

	// Synthetic call without ID
	res2, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "suggest_listing_price",
		Arguments: map[string]any{
			"title":        "ThinkPad T14 Gen 2",
			"category_id":  39,
			"asking_price": 1120,
		},
	})
	if err != nil || res2.IsError {
		t.Fatalf("synthetic suggest_listing_price failed: err=%v res=%+v", err, res2)
	}
	var doc2 domain.PriceSuggestion
	if err := json.Unmarshal([]byte(assertToolText(t, res2)), &doc2); err != nil {
		t.Fatalf("decode PriceSuggestion 2: %v", err)
	}
	if doc2.Comparison == nil || doc2.Comparison.Position != "competitive" {
		t.Fatalf("expected competitive comparison for 1120 vs 1150, got %+v", doc2.Comparison)
	}
}

type brandStubGateway struct {
	stubGateway
	brands []domain.Brand
	models map[int][]domain.Model
}

func (g *brandStubGateway) Brands(context.Context, int) ([]domain.Brand, domain.BrandMeta, error) {
	return g.brands, domain.BrandMeta{}, nil
}

func (g *brandStubGateway) Models(_ context.Context, _, brandID int) ([]domain.Model, error) {
	return g.models[brandID], nil
}

func TestRunMCPSearchExcludeBrandAndModel(t *testing.T) {
	gw := &brandStubGateway{
		brands: []domain.Brand{
			{ID: 55, Name: "Smart"},
			{ID: 23, Name: "Peugeot"},
			{ID: 9, Name: "Audi"},
		},
		stubGateway: stubGateway{
			result: domain.SearchResult{
				Ads: []domain.Ad{
					{ID: 1, Title: "2015 automatik full", CategoryID: 18, BrandID: 55, Price: 9000, Available: true, Status: "active"},
					{ID: 2, Title: "Peugeot 3008 1.6 HDi", CategoryID: 18, BrandID: 23, Price: 18000, Available: true, Status: "active"},
					{ID: 3, Title: "Audi A4 smart oprema", CategoryID: 18, BrandID: 9, Price: 21000, Available: true, Status: "active"},
					{ID: 4, Title: "Smart ForTwo cabrio", CategoryID: 18, BrandID: 0, Price: 8000, Available: true, Status: "active"},
				},
				Meta: domain.SearchMeta{Total: 4, LastPage: 1, CurrentPage: 1, PerPage: 20},
			},
		},
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID:   18,
		ExcludeBrand: []string{"Smart"},
		ExcludeModel: []string{"ForTwo,3008"},
	})
	if err != nil {
		t.Fatalf("runMCPSearch: %v", err)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != 3 {
		t.Fatalf("expected only Audi A4 (ID 3), got %+v", doc.Items)
	}
	var hasBrandReport, hasModelReport bool
	for _, f := range doc.Filters {
		if f.Name == "exclude_brand" && f.Source == domain.FilterClient && f.Applied {
			hasBrandReport = true
		}
		if f.Name == "exclude_model" && f.Source == domain.FilterClient && f.Applied {
			hasModelReport = true
		}
	}
	if !hasBrandReport || !hasModelReport {
		t.Fatalf("expected exclude_brand and exclude_model reports in Filters, got %+v", doc.Filters)
	}
}

type concurrencyTrackingGateway struct {
	stubGateway
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	delay       time.Duration
}

func (g *concurrencyTrackingGateway) SearchAds(ctx context.Context, q domain.SearchQuery) (domain.SearchResult, error) {
	if q.Keyword == "" {
		cur := g.inFlight.Add(1)
		for {
			prev := g.maxInFlight.Load()
			if cur <= prev || g.maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer g.inFlight.Add(-1)
		select {
		case <-time.After(g.delay):
		case <-ctx.Done():
			return domain.SearchResult{}, ctx.Err()
		}
	}
	return domain.SearchResult{
		Ads: []domain.Ad{
			{ID: 1, CategoryID: 31, Title: "Samsung Galaxy S24", Price: 500, State: "used", Available: true, Status: "active"},
		},
		Meta: domain.SearchMeta{CurrentPage: 1, LastPage: 1, Total: 1, PerPage: 20},
	}, nil
}

func TestMCPFindDealsSequentialSemaphore(t *testing.T) {
	gw := &concurrencyTrackingGateway{delay: 60 * time.Millisecond}
	cs, cleanup := connectTestServer(t, gw)
	defer cleanup()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{
				Name: "find_deals",
				Arguments: map[string]any{
					"category_id":    31,
					"verify_details": false,
					"max_pages":      1,
				},
			})
			if err != nil {
				errs <- err
				return
			}
			if res.IsError {
				errs <- context.Canceled
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("find_deals failed: %v", err)
	}
	if got := gw.maxInFlight.Load(); got != 1 {
		t.Fatalf("expected find_deals semaphore to enforce max concurrency 1, saw %d concurrent", got)
	}
}

func TestMCPRateLimitedErrorIncludesRetryAfterSeconds(t *testing.T) {
	err := formatToolError(&port.APIError{
		Status:     http.StatusTooManyRequests,
		Method:     http.MethodGet,
		Endpoint:   "/search",
		RetryAfter: 37 * time.Second,
		Message:    "retry after 37s (retry_after_seconds=37)",
		Err:        port.ErrRateLimited,
	})
	if err == nil {
		t.Fatal("expected non-nil formatted error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "[RATE_LIMITED]") || !strings.Contains(msg, `"retry_after_seconds":37`) {
		t.Fatalf("expected structured RATE_LIMITED with retry_after_seconds=37, got %q", msg)
	}
}

type geoVehicleStubGateway struct {
	stubGateway
	lastQuery domain.SearchQuery
	countries []domain.Country
	cities    map[int][]domain.City
	details   map[int]domain.ListingDetail
}

func (g *geoVehicleStubGateway) SearchAds(_ context.Context, q domain.SearchQuery) (domain.SearchResult, error) {
	g.lastQuery = q
	return g.result, nil
}

func (g *geoVehicleStubGateway) Locations(context.Context) ([]domain.Country, error) {
	return g.countries, nil
}

func (g *geoVehicleStubGateway) Cities(_ context.Context, cantonID int) ([]domain.City, error) {
	return g.cities[cantonID], nil
}

func (g *geoVehicleStubGateway) Listing(_ context.Context, id int) (domain.ListingDetail, error) {
	if d, ok := g.details[id]; ok {
		return d, nil
	}
	return domain.ListingDetail{}, nil
}

func TestRunMCPSearchGeoFilterAndDistanceSort(t *testing.T) {
	gw := &geoVehicleStubGateway{
		countries: []domain.Country{{
			ID: 1,
			Cantons: []domain.Canton{
				{ID: 9, Name: "Kanton Sarajevo"},
				{ID: 3, Name: "Tuzlanski kanton"},
			},
		}},
		cities: map[int][]domain.City{
			9: {
				{ID: 100, Name: "Sarajevo", CantonID: 9, Location: domain.Coordinates{Lat: "43.8563", Lon: "18.4131"}},
				{ID: 101, Name: "Ilidža", CantonID: 9, Location: domain.Coordinates{Lat: "43.8300", Lon: "18.3000"}},
			},
			3: {
				{ID: 200, Name: "Tuzla", CantonID: 3, Location: domain.Coordinates{Lat: "44.5384", Lon: "18.6671"}},
			},
		},
		stubGateway: stubGateway{
			result: domain.SearchResult{
				Ads: []domain.Ad{
					{ID: 3, Title: "Car Tuzla", Price: 15000, CityID: 200, Available: true, Status: "active"},
					{ID: 2, Title: "Car Ilidza", Price: 14000, CityID: 101, Available: true, Status: "active"},
					{ID: 1, Title: "Car Sarajevo", Price: 16000, CityID: 100, Available: true, Status: "active"},
				},
				Meta: domain.SearchMeta{Total: 3, LastPage: 1, CurrentPage: 1, PerPage: 20},
			},
		},
	}

	// Radius filter: Sarajevo + Ilidza are within 20 km; Tuzla (~80 km) is excluded.
	radius20 := 20.0
	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		Near:     "Sarajevo",
		RadiusKM: &radius20,
	})
	if err != nil {
		t.Fatalf("runMCPSearch near+radius: %v", err)
	}
	if len(doc.Items) != 2 {
		t.Fatalf("expected 2 items within 20km of Sarajevo, got %d: %+v", len(doc.Items), doc.Items)
	}
	for _, it := range doc.Items {
		if it.DistanceKM == nil {
			t.Errorf("item %d missing distance_km", it.ID)
		} else if *it.DistanceKM > 20 {
			t.Errorf("item %d distance_km = %.2f, want <= 20", it.ID, *it.DistanceKM)
		}
	}

	// sort_by="distance" without explicit radius_km sorts all results nearest-first
	// without applying the 50 km cutoff, and must not send sort_by=distance to upstream API.
	doc, err = runMCPSearch(context.Background(), gw, searchArgs{
		Near:   "43.8563,18.4131",
		SortBy: "distance",
	})
	if err != nil {
		t.Fatalf("runMCPSearch sort_by=distance: %v", err)
	}
	if gw.lastQuery.SortBy != "" {
		t.Errorf("upstream SearchAds SortBy = %q, want empty for client-side distance sort", gw.lastQuery.SortBy)
	}
	if len(doc.Items) != 3 {
		t.Fatalf("expected all 3 items with sort_by=distance, got %d", len(doc.Items))
	}
	if doc.Items[0].ID != 1 || doc.Items[1].ID != 2 || doc.Items[2].ID != 3 {
		t.Errorf("unexpected distance order: [%d, %d, %d], want [1, 2, 3]", doc.Items[0].ID, doc.Items[1].ID, doc.Items[2].ID)
	}
	if doc.Items[0].DistanceKM == nil || *doc.Items[0].DistanceKM > 0.1 {
		t.Errorf("nearest item distance_km = %v, want ~0", doc.Items[0].DistanceKM)
	}
	if doc.Items[2].DistanceKM == nil || *doc.Items[2].DistanceKM < 70 {
		t.Errorf("farthest item (Tuzla) distance_km = %v, want > 70", doc.Items[2].DistanceKM)
	}

	// sort_by="distance" without near must fail.
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{SortBy: "distance"}); err == nil {
		t.Error("expected error for sort_by=distance without near")
	}

	// Negative radius_km must fail.
	neg := -5.0
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{Near: "Sarajevo", RadiusKM: &neg}); err == nil {
		t.Error("expected error for negative radius_km")
	}
}

func TestRunMCPSearchVehicleShorthandFilters(t *testing.T) {
	ip := func(v int) *int { return &v }
	// 1) With category_id + filterable attributes: vehicle shorthands map to ServerAttributes.
	gwServer := &geoVehicleStubGateway{
		stubGateway: stubGateway{
			attrs: []domain.CategoryAttribute{
				{ID: 1, Type: "enum", Name: "gorivo", DisplayName: "Gorivo", Options: []string{"Dizel", "Benzin", "Hibrid"}},
				{ID: 2, Type: "enum", Name: "transmisija", DisplayName: "Transmisija", Options: []string{"Manuelni", "Automatik"}},
				{ID: 3, Type: "number", Name: "godiste", DisplayName: "Godište"},
				{ID: 4, Type: "number", Name: "kilometra-a", DisplayName: "Kilometraža"},
				{ID: 5, Type: "number", Name: "kilovata-kw", DisplayName: "Kilovata (kW)"},
			},
			result: domain.SearchResult{
				Ads: []domain.Ad{
					{
						ID: 10, Title: "Audi A4 2.0 TDI 2018 Automatik", Price: 32000, Available: true, Status: "active",
						Year: ip(2018), KM: ip(145000), Fuel: "Dizel", PowerKW: ip(110), Transmission: "Automatik",
					},
					{
						ID: 11, Title: "VW Golf 2012 Benzin", Price: 12000, Available: true, Status: "active",
						Year: ip(2012), KM: ip(220000), Fuel: "Benzin", PowerKW: ip(77), Transmission: "Manuelni",
					},
				},
				Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 20},
			},
		},
	}

	doc, err := runMCPSearch(context.Background(), gwServer, searchArgs{
		CategoryID:   18,
		MinYear:      2015,
		MaxYear:      2020,
		MinKM:        100000,
		MaxKM:        180000,
		MinHP:        140, // ~103 kW
		MaxHP:        160, // ~118 kW
		Fuel:         "diesel",
		Transmission: "automatic",
	})
	if err != nil {
		t.Fatalf("runMCPSearch vehicle server filters: %v", err)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != 10 {
		t.Fatalf("expected only ad 10 to match vehicle filters, got %+v", doc.Items)
	}
	seenServerCodes := map[string]bool{}
	for _, f := range gwServer.lastQuery.ServerAttributes {
		seenServerCodes[f.Descriptor.Code] = true
	}
	for _, code := range []string{"gorivo", "transmisija", "godiste", "kilometra-a", "kilovata-kw"} {
		if !seenServerCodes[code] {
			t.Errorf("expected server attribute %q to be resolved, got %+v", code, gwServer.lastQuery.ServerAttributes)
		}
	}

	// 2) Without category_id: vehicle shorthands fall back to client-side filtering
	// (including detail hydration for power_kw / transmission).
	gwClient := &geoVehicleStubGateway{
		details: map[int]domain.ListingDetail{
			20: {
				ID: 20, Title: "BMW 320d 2019", Price: 38000, Status: "active",
				Attributes: []domain.Attribute{
					{Name: "Godište", Value: "2019"},
					{Name: "Kilometraža", Value: "130000"},
					{Name: "Gorivo", Value: "Dizel"},
					{Name: "Kilovata (kW)", Value: "140"},
					{Name: "Transmisija", Value: "Automatik"},
				},
			},
			21: {
				ID: 21, Title: "BMW 316d 2019", Price: 30000, Status: "active",
				Attributes: []domain.Attribute{
					{Name: "Godište", Value: "2019"},
					{Name: "Kilometraža", Value: "130000"},
					{Name: "Gorivo", Value: "Dizel"},
					{Name: "Kilovata (kW)", Value: "85"},
					{Name: "Transmisija", Value: "Manuelni"},
				},
			},
		},
		stubGateway: stubGateway{
			result: domain.SearchResult{
				Ads: []domain.Ad{
					{ID: 20, Title: "BMW 320d 2019", Price: 38000, Available: true, Status: "active", Year: ip(2019), KM: ip(130000), Fuel: "Dizel"},
					{ID: 21, Title: "BMW 316d 2019", Price: 30000, Available: true, Status: "active", Year: ip(2019), KM: ip(130000), Fuel: "Dizel"},
				},
				Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 20},
			},
		},
	}

	doc, err = runMCPSearch(context.Background(), gwClient, searchArgs{
		MinPower:     120,
		MaxPower:     160,
		Transmission: "automatic",
	})
	if err != nil {
		t.Fatalf("runMCPSearch vehicle client fallback: %v", err)
	}
	if len(doc.Items) != 1 || doc.Items[0].ID != 20 {
		t.Fatalf("expected only ad 20 to match client vehicle filters, got %+v", doc.Items)
	}
}

type multiQueryStubGateway struct {
	stubGateway
	queries []domain.SearchQuery
	handler func(q domain.SearchQuery) domain.SearchResult
	details map[int]domain.ListingDetail
	brands  []domain.Brand
}

func (g *multiQueryStubGateway) SearchAds(_ context.Context, q domain.SearchQuery) (domain.SearchResult, error) {
	g.queries = append(g.queries, q)
	if g.handler != nil {
		return g.handler(q), nil
	}
	return g.result, nil
}

func (g *multiQueryStubGateway) Listing(_ context.Context, id int) (domain.ListingDetail, error) {
	if g.details != nil {
		if d, ok := g.details[id]; ok {
			return d, nil
		}
	}
	return g.detail, nil
}

func (g *multiQueryStubGateway) Brands(_ context.Context, _ int) ([]domain.Brand, domain.BrandMeta, error) {
	return g.brands, domain.BrandMeta{}, nil
}

func TestSearchArgsPluralToQuery(t *testing.T) {
	q := searchArgs{
		Keyword:   "thinkpad | elitebook",
		BrandID:   7,
		BrandIDs:  []int{7, 12, 0, -1},
		ModelID:   100,
		ModelIDs:  []int{101, 100},
		CantonID:  3,
		CantonIDs: []int{9, 3},
		CityID:    120,
		CityIDs:   []int{121, 120},
	}.toQuery()

	if q.Keyword != "thinkpad" {
		t.Errorf("keyword = %q, want thinkpad", q.Keyword)
	}
	if q.BrandID != nil || len(q.BrandIDs) != 2 || q.BrandIDs[0] != 7 || q.BrandIDs[1] != 12 {
		t.Errorf("brands = singular:%v plural:%v, want nil and [7 12]", q.BrandID, q.BrandIDs)
	}
	if q.ModelID != nil || len(q.ModelIDs) != 2 || q.ModelIDs[0] != 100 || q.ModelIDs[1] != 101 {
		t.Errorf("models = singular:%v plural:%v, want nil and [100 101]", q.ModelID, q.ModelIDs)
	}
	if q.CantonID != nil || len(q.CantonIDs) != 2 || q.CantonIDs[0] != 3 || q.CantonIDs[1] != 9 {
		t.Errorf("cantons = singular:%v plural:%v, want nil and [3 9]", q.CantonID, q.CantonIDs)
	}
	if q.CityID != nil || len(q.CityIDs) != 2 || q.CityIDs[0] != 120 || q.CityIDs[1] != 121 {
		t.Errorf("cities = singular:%v plural:%v, want nil and [120 121]", q.CityID, q.CityIDs)
	}
}

func TestRunMCPSearchMultiCategoryMergeAndDedupe(t *testing.T) {
	gw := &multiQueryStubGateway{
		handler: func(q domain.SearchQuery) domain.SearchResult {
			cat := 0
			if q.CategoryID != nil {
				cat = *q.CategoryID
			}
			switch cat {
			case 18:
				return domain.SearchResult{
					Ads: []domain.Ad{
						{ID: 1, Title: "Golf 7 TDI", Price: 18000, UserID: 10, Available: true, Status: "active"},
						{ID: 2, Title: "Shared Listing", Price: 15000, UserID: 11, Available: true, Status: "active"},
					},
					Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 20},
				}
			case 23:
				return domain.SearchResult{
					Ads: []domain.Ad{
						{ID: 2, Title: "Shared Listing", Price: 15000, UserID: 11, Available: true, Status: "active"},
						{ID: 3, Title: "Stan Sarajevo 65m2", Price: 190000, UserID: 12, Available: true, Status: "active"},
					},
					Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: 1, PerPage: 20},
				}
			default:
				return domain.SearchResult{}
			}
		},
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID:  18,
		CategoryIDs: []int{18, 23},
	})
	if err != nil {
		t.Fatalf("runMCPSearch multi-category: %v", err)
	}
	if len(gw.queries) != 2 {
		t.Fatalf("expected 2 category queries, got %d", len(gw.queries))
	}
	if len(doc.Items) != 3 {
		t.Fatalf("expected 3 deduplicated items, got %d: %+v", len(doc.Items), doc.Items)
	}
	// Verify category IDs were stamped on each ad from its sub-query.
	gotCats := map[int]int{}
	for _, it := range doc.Items {
		if it.Category != nil {
			gotCats[it.ID] = it.Category.ID
		}
	}
	if gotCats[1] != 18 || gotCats[2] != 18 || gotCats[3] != 23 {
		t.Errorf("unexpected stamped category IDs: %+v", gotCats)
	}

	// Reject attribute filters and model filters when multiple categories are given.
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryIDs: []int{18, 23},
		Attrs:       []string{"gorivo:dizel"},
	}); err == nil {
		t.Errorf("expected error when attrs used with multiple category_ids")
	}
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryIDs: []int{18, 23},
		ModelIDs:    []int{101, 102},
	}); err == nil {
		t.Errorf("expected error when model_ids used with multiple category_ids")
	}
}

func TestRunMCPSearchMultiLocationAndBrands(t *testing.T) {
	gw := &multiQueryStubGateway{
		handler: func(q domain.SearchQuery) domain.SearchResult {
			return domain.SearchResult{
				Ads:  []domain.Ad{{ID: 50, Title: "Audi A4 Sarajevo", Price: 25000, Available: true, Status: "active"}},
				Meta: domain.SearchMeta{Total: 1, LastPage: 1, CurrentPage: 1, PerPage: 20},
			}
		},
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID: 18,
		BrandID:    9,
		BrandIDs:   []int{9, 54},
		ModelIDs:   []int{201, 202},
		CantonID:   3,
		CantonIDs:  []int{9},
		CityID:     100,
		CityIDs:    []int{120},
	})
	if err != nil {
		t.Fatalf("runMCPSearch multi-location/brand: %v", err)
	}
	if len(gw.queries) != 1 {
		t.Fatalf("expected 1 combined server query, got %d", len(gw.queries))
	}
	q := gw.queries[0]
	if len(q.BrandIDs) != 2 || q.BrandIDs[0] != 9 || q.BrandIDs[1] != 54 {
		t.Errorf("BrandIDs = %v, want [9 54]", q.BrandIDs)
	}
	if len(q.ModelIDs) != 2 || q.ModelIDs[0] != 201 || q.ModelIDs[1] != 202 {
		t.Errorf("ModelIDs = %v, want [201 202]", q.ModelIDs)
	}
	if len(q.CantonIDs) != 2 || q.CantonIDs[0] != 3 || q.CantonIDs[1] != 9 {
		t.Errorf("CantonIDs = %v, want [3 9]", q.CantonIDs)
	}
	if len(q.CityIDs) != 2 || q.CityIDs[0] != 100 || q.CityIDs[1] != 120 {
		t.Errorf("CityIDs = %v, want [100 120]", q.CityIDs)
	}

	reportVals := map[string]string{}
	for _, r := range doc.Filters {
		reportVals[r.Name] = r.Value
	}
	if reportVals["brand"] != "9,54" || reportVals["model"] != "201,202" || reportVals["canton"] != "3,9" || reportVals["city"] != "100,120" {
		t.Errorf("unexpected filter reports: %+v", reportVals)
	}
}

func TestRunMCPSearchOrKeywordsMergeAndDedupe(t *testing.T) {
	gw := &multiQueryStubGateway{
		handler: func(q domain.SearchQuery) domain.SearchResult {
			switch q.Keyword {
			case "thinkpad":
				return domain.SearchResult{
					Ads: []domain.Ad{
						{ID: 101, Title: "Lenovo ThinkPad T14", Price: 1200, UserID: 50, Available: true, Status: "active"},
						{ID: 102, Title: "Lenovo ThinkPad X1 Carbon", Price: 1800, UserID: 51, Available: true, Status: "active"},
					},
					Meta: domain.SearchMeta{Total: 2, LastPage: 3, CurrentPage: q.Page, PerPage: 20},
				}
			case "elitebook":
				return domain.SearchResult{
					Ads: []domain.Ad{
						{ID: 102, Title: "Lenovo ThinkPad X1 Carbon", Price: 1800, UserID: 51, Available: true, Status: "active"},
						{ID: 103, Title: "HP EliteBook 840 G8", Price: 1150, UserID: 52, Available: true, Status: "active"},
					},
					Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: q.Page, PerPage: 20},
				}
			case "latitude":
				return domain.SearchResult{
					Ads: []domain.Ad{
						{ID: 104, Title: "HP EliteBook 840 G8", Price: 1250, UserID: 52, Available: true, Status: "active"},
						{ID: 105, Title: "Dell Latitude 7420", Price: 1100, UserID: 53, Available: true, Status: "active"},
					},
					Meta: domain.SearchMeta{Total: 2, LastPage: 1, CurrentPage: q.Page, PerPage: 20},
				}
			default:
				return domain.SearchResult{}
			}
		},
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		Keyword:    "thinkpad | elitebook",
		OrKeywords: []string{"elitebook OR latitude"},
		AllPages:   true,
		MaxPages:   2,
	})
	if err != nil {
		t.Fatalf("runMCPSearch or_keywords: %v", err)
	}
	// thinkpad has 3 pages (bounded by max_pages=2 -> 2 calls), elitebook 1 call, latitude 1 call = 4 calls total.
	if len(gw.queries) != 4 {
		t.Fatalf("expected 4 paged sub-queries, got %d: %+v", len(gw.queries), gw.queries)
	}
	if !doc.Meta.HasMore {
		t.Errorf("expected Meta.HasMore=true because thinkpad had LastPage=3 > max_pages=2")
	}
	// Exact duplicate ID 102 is merged; near-duplicate (ID 103 & 104 same seller + title) is deduped -> 4 items (101, 102, 103, 105).
	if len(doc.Items) != 4 {
		t.Fatalf("expected 4 deduplicated items, got %d: %+v", len(doc.Items), doc.Items)
	}
	foundQ := false
	for _, r := range doc.Filters {
		if r.Name == "q" && r.Kind == "text-or" && r.Value == "thinkpad | elitebook | latitude" {
			foundQ = true
		}
	}
	if !foundQ {
		t.Errorf("expected text-or filter report 'thinkpad | elitebook | latitude', got %+v", doc.Filters)
	}
}

func TestRunMCPSearchFastCountAndCountOnly(t *testing.T) {
	gw := &multiQueryStubGateway{
		handler: func(q domain.SearchQuery) domain.SearchResult {
			return domain.SearchResult{
				Ads: []domain.Ad{
					{ID: 1, Title: "Golf 7 Dizel 2016", Price: 18000, Available: true, Status: "active"},
					{ID: 2, Title: "Golf 7 Sold", Price: 16000, Available: false, Status: "sold"},
				},
				Meta: domain.SearchMeta{Total: 145, LastPage: 8, CurrentPage: q.Page, PerPage: 20},
			}
		},
	}

	// 1. fast_count fetches only page 1 even if all_pages=true, and returns server Total.
	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		Keyword:   "golf",
		AllPages:  true,
		FastCount: true,
	})
	if err != nil {
		t.Fatalf("runMCPSearch fast_count: %v", err)
	}
	if len(gw.queries) != 1 {
		t.Fatalf("fast_count must fetch only page 1, got %d queries", len(gw.queries))
	}
	if doc.Count == nil || *doc.Count != 145 {
		t.Fatalf("fast_count = %v, want 145", doc.Count)
	}
	if len(doc.Items) != 0 {
		t.Fatalf("fast_count must omit items, got %d", len(doc.Items))
	}
	shaped, err := domain.ShapeSearchDocument(doc, nil, true)
	if err != nil {
		t.Fatalf("ShapeSearchDocument fast_count: %v", err)
	}
	raw, _ := json.Marshal(shaped)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal fast_count: %v", err)
	}
	if _, hasItems := m["items"]; hasItems {
		t.Errorf("fast_count JSON must omit 'items' key, got: %s", string(raw))
	}
	if int(m["count"].(float64)) != 145 {
		t.Errorf("fast_count JSON count = %v, want 145", m["count"])
	}

	// 2. count_only applies client filters (availability=available) and omits items while preserving facets/price_stats.
	gw.queries = nil
	doc2, err := runMCPSearch(context.Background(), gw, searchArgs{
		Keyword:    "golf",
		CountOnly:  true,
		Facets:     []string{"fuel"},
		PriceStats: true,
	})
	if err != nil {
		t.Fatalf("runMCPSearch count_only: %v", err)
	}
	if doc2.Count == nil || *doc2.Count != 1 {
		t.Fatalf("count_only = %v, want 1 (sold ad filtered out)", doc2.Count)
	}
	if len(doc2.Items) != 0 || doc2.Meta.Returned != 0 || doc2.Meta.Matched != 1 {
		t.Fatalf("unexpected count_only items/meta: items=%d meta=%+v", len(doc2.Items), doc2.Meta)
	}
	if doc2.Meta.PriceStats == nil || doc2.Meta.PriceStats.Median != 18000 {
		t.Fatalf("expected price_stats median=18000, got %+v", doc2.Meta.PriceStats)
	}
	if len(doc2.Facets) != 1 || doc2.Facets[0].Name != "fuel" {
		t.Fatalf("expected fuel facet on count_only, got %+v", doc2.Facets)
	}
	shaped2, err := domain.ShapeSearchDocument(doc2, nil, true)
	if err != nil {
		t.Fatalf("ShapeSearchDocument count_only: %v", err)
	}
	raw2, _ := json.Marshal(shaped2)
	var m2 map[string]any
	_ = json.Unmarshal(raw2, &m2)
	if _, hasItems := m2["items"]; hasItems {
		t.Errorf("count_only JSON must omit 'items' key, got: %s", string(raw2))
	}
}

func TestRunMCPSearchFacetsPriceStatsAndCurrency(t *testing.T) {
	gw := &multiQueryStubGateway{
		brands: []domain.Brand{
			{ID: 7, Name: "Volkswagen"},
			{ID: 9, Name: "Audi"},
		},
		handler: func(q domain.SearchQuery) domain.SearchResult {
			return domain.SearchResult{
				Ads: []domain.Ad{
					{
						ID: 1, Title: "VW Golf 7 2016 Dizel", CategoryID: 18, BrandID: 7, Price: 10000, UserType: "private", Available: true, Status: "active",
						Special: []domain.SpecialLabel{{Label: "Gorivo", Value: "Dizel"}, {Label: "Godište", Value: "2016"}},
					},
					{
						ID: 2, Title: "VW Passat 2018 Dizel", CategoryID: 18, BrandID: 7, Price: 20000, UserType: "shop", Available: true, Status: "active",
						Special: []domain.SpecialLabel{{Label: "Gorivo", Value: "Dizel"}, {Label: "Godište", Value: "2018"}},
					},
					{
						ID: 3, Title: "Audi A4 2018 Benzin", CategoryID: 18, BrandID: 9, Price: 30000, UserType: "shop", Available: true, Status: "active",
						Special: []domain.SpecialLabel{{Label: "Gorivo", Value: "Benzin"}, {Label: "Godište", Value: "2018"}},
					},
				},
				Meta: domain.SearchMeta{Total: 3, LastPage: 1, CurrentPage: 1, PerPage: 20},
			}
		},
	}

	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID: 18,
		Facets:     []string{"brand", "fuel,year"},
		PriceStats: true,
	})
	if err != nil {
		t.Fatalf("runMCPSearch facets+price_stats: %v", err)
	}
	if len(doc.Facets) != 3 {
		t.Fatalf("expected 3 facets (brand, fuel, year), got %+v", doc.Facets)
	}
	if doc.Facets[0].Name != "brand" || doc.Facets[0].Values[0].Value != "Volkswagen" || doc.Facets[0].Values[0].Count != 2 {
		t.Errorf("unexpected brand facet: %+v", doc.Facets[0])
	}
	if doc.Facets[1].Name != "fuel" || doc.Facets[1].Values[0].Value != "dizel" || doc.Facets[1].Values[0].Count != 2 {
		t.Errorf("unexpected fuel facet: %+v", doc.Facets[1])
	}
	if doc.Facets[2].Name != "year" || doc.Facets[2].Values[0].Value != "2018" || doc.Facets[2].Values[0].Count != 2 {
		t.Errorf("unexpected year facet: %+v", doc.Facets[2])
	}
	ps := doc.Meta.PriceStats
	if ps == nil || ps.Count != 3 || ps.Min != 10000 || ps.Median != 20000 || ps.Mean != 20000 || ps.Max != 30000 {
		t.Fatalf("unexpected price_stats: %+v", ps)
	}
	if ps.Private == nil || ps.Shop == nil || ps.Private.Mean != 10000 || ps.Shop.Mean != 25000 {
		t.Errorf("expected private/shop breakdowns, got private=%+v shop=%+v", ps.Private, ps.Shop)
	}

	// EUR currency converts price_stats using 1 EUR = 1.95583 KM.
	docEUR, err := runMCPSearch(context.Background(), gw, searchArgs{
		CategoryID: 18,
		PriceStats: true,
		Currency:   "eur",
	})
	if err != nil {
		t.Fatalf("runMCPSearch EUR: %v", err)
	}
	if docEUR.Currency != domain.CurrencyEUR {
		t.Errorf("doc.Currency = %q, want EUR", docEUR.Currency)
	}
	if docEUR.Meta.PriceStats == nil || docEUR.Meta.PriceStats.Currency != domain.CurrencyEUR {
		t.Fatalf("expected EUR price_stats, got %+v", docEUR.Meta.PriceStats)
	}
	wantMedianEUR := 10225.84 // round2(20000 / 1.95583)
	if docEUR.Meta.PriceStats.Median != wantMedianEUR {
		t.Errorf("EUR median = %.2f, want %.2f", docEUR.Meta.PriceStats.Median, wantMedianEUR)
	}

	// Validation errors.
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{Facets: []string{"bogus"}}); err == nil {
		t.Errorf("expected error for unknown facet field")
	}
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{Currency: "USD"}); err == nil {
		t.Errorf("expected error for unsupported currency")
	}
}

func TestRunMCPSearchBudgetEURAndExtraFilters(t *testing.T) {
	origHigh := 10000.0
	origLow := 5000.0
	gw := &multiQueryStubGateway{
		handler: func(q domain.SearchQuery) domain.SearchResult {
			return domain.SearchResult{
				Ads: []domain.Ad{
					{
						ID: 1, Title: "Golf 7 R-Line Dizel", Price: 7000,
						HasDiscount: true, OriginalPrice: &origHigh, // 30% discount
						Images: []string{"a.jpg", "b.jpg", "c.jpg"},
						Available: true, Status: "active",
					},
					{
						ID: 2, Title: "Golf 7 Basic", Price: 4500,
						HasDiscount: true, OriginalPrice: &origLow, // 10% discount
						Images: []string{"a.jpg"},
						Available: true, Status: "active",
					},
					{
						ID: 3, Title: "Passat B8 R-Line", Price: 12000,
						HasDiscount: false,
						Images: []string{"a.jpg", "b.jpg", "c.jpg", "d.jpg"},
						Available: true, Status: "active",
					},
				},
				Meta: domain.SearchMeta{Total: 3, LastPage: 1, CurrentPage: 1, PerPage: 20},
			}
		},
		details: map[int]domain.ListingDetail{
			1: {
				ID: 1, Title: "Golf 7 R-Line Dizel", Price: 7000, Status: "active", Available: true,
				Additional:   domain.Additional{Description: "Odlično stanje, servisna knjiga"},
				FreeDelivery: true,
				Attributes: []domain.Attribute{
					{Name: "ABS", Value: "Da"},
					{Name: "ESP", Value: "Da"},
				},
			},
			2: {
				ID: 2, Title: "Golf 7 Basic", Price: 4500, Status: "active", Available: true,
				Additional:   domain.Additional{Description: ""},
				FreeDelivery: false,
				Attributes: []domain.Attribute{
					{Name: "ABS", Value: "Da"},
				},
			},
		},
	}

	// 1. budget_eur converts at 1 EUR = 1.95583 KM (5000 EUR -> 9779 KM) and excludes ad 3 (12000 KM).
	doc, err := runMCPSearch(context.Background(), gw, searchArgs{
		BudgetEUR: 5000,
	})
	if err != nil {
		t.Fatalf("runMCPSearch budget_eur: %v", err)
	}
	if len(gw.queries) != 1 || gw.queries[0].PriceTo == nil || *gw.queries[0].PriceTo != 9779 {
		t.Fatalf("expected server price_to=9779 from budget_eur=5000, got %+v", gw.queries)
	}
	if len(doc.Items) != 2 {
		t.Fatalf("expected 2 items <= 9779 KM, got %d", len(doc.Items))
	}

	// 2. only_discounted + min_discount + min_photos + title_contains.
	doc2, err := runMCPSearch(context.Background(), gw, searchArgs{
		OnlyDiscounted: true,
		MinDiscount:    20,
		MinPhotos:      3,
		TitleContains:  []string{"word:golf", "/r-line/"},
		SortBy:         "discount",
	})
	if err != nil {
		t.Fatalf("runMCPSearch card filters: %v", err)
	}
	if len(doc2.Items) != 1 || doc2.Items[0].ID != 1 {
		t.Fatalf("expected only ad 1 to match discount/photos/title filters, got %+v", doc2.Items)
	}

	// 3. delivery + has_description + require (detail-hydrating filters).
	doc3, err := runMCPSearch(context.Background(), gw, searchArgs{
		BudgetEUR:      5000,
		Delivery:       true,
		HasDescription: true,
		Require:        []string{"abs,esp"},
	})
	if err != nil {
		t.Fatalf("runMCPSearch detail filters: %v", err)
	}
	if len(doc3.Items) != 1 || doc3.Items[0].ID != 1 {
		t.Fatalf("expected only ad 1 to match delivery/has_description/require, got %+v", doc3.Items)
	}

	// 4. Validation errors.
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{BudgetEUR: -10}); err == nil {
		t.Errorf("expected error for negative budget_eur")
	}
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{MinDiscount: 150}); err == nil {
		t.Errorf("expected error for min_discount > 100")
	}
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{MinPhotos: -1}); err == nil {
		t.Errorf("expected error for negative min_photos")
	}
	if _, err := runMCPSearch(context.Background(), gw, searchArgs{TitleContains: []string{"/[unclosed/"}}); err == nil {
		t.Errorf("expected error for invalid title_contains regex")
	}
}
