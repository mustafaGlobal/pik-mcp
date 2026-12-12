package pik

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const shopSearchFixture = `{"current_page":1,"data":[
 {"id":101,"username":"alatishop","avatar":"https://cdn.example/a.jpg","listings":1500,"package_id":4,"package_name":"Platinum",
  "cover_image":"javascript:alert(1)","medals":[
   {"type":"years","text":"Medalja za više od 10 godina","value":14,"url":"https://cdn.example/m.png"},
   {"type":"verification","text":"Korisnik je verifikovao telefon i email"},
   {"type":"address","text":"Verifikovana adresa"},
   {"type":"delivery","text":"20 brzih dostava","value":20},
   {"type":"platinum_shop","text":"Platinum PIK Shop"}]},
 {"id":102,"username":"novi\u001b[31mshop","avatar":"","listings":0,"package_id":2,"package_name":"Silver","cover_image":null,"medals":[]},
 {"id":103,"username":"tihishop","listings":null},
 {"id":null,"username":"bezid"},
 {"id":104,"username":""},
 "garbage"
],"first_page_url":"x","from":1,"last_page":2,"per_page":40,"to":3,"total":43}`

func TestSearchShops(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	var hits atomic.Int32
	var lastURI atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastURI.Store(r.URL.Path + "?" + r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/shops/search":
			switch r.URL.Query().Get("q") {
			case "alati":
				_, _ = w.Write([]byte(shopSearchFixture))
			case "nema":
				_, _ = w.Write([]byte(`{"current_page":1,"data":[],"last_page":1,"per_page":40,"total":0}`))
			case "kraj":
				_, _ = w.Write([]byte(`{"current_page":5,"data":[],"last_page":2,"per_page":40,"total":43}`))
			case "boom":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"type":"validation_failed","status":422,"message":"bad"}}`))
			}
		case "/shops":
			_, _ = w.Write([]byte(`{"data":[{"id":7,"username":"dirshop","avatar":"","listings":null}],
				"meta":{"current_page":1,"last_page":267,"per_page":50,"total":13303}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	var _ port.PikShopsGateway = client
	ctx := context.Background()

	res, err := client.SearchShops(ctx, domain.ShopSearchQuery{Query: "  alati ", CityID: 77})
	if err != nil {
		t.Fatal(err)
	}
	if got := lastURI.Load().(string); got != "/shops/search?city_id=77&page=1&q=alati" {
		t.Fatalf("request = %q", got)
	}
	if res.Mode != domain.ShopModeSearch || res.Query != "alati" || res.Page != 1 || !res.HasMore || res.Warning != "" {
		t.Fatalf("page = %+v", res)
	}
	if res.Total == nil || *res.Total != 43 || res.LastPage == nil || *res.LastPage != 2 || res.PerPage == nil || *res.PerPage != 40 {
		t.Fatalf("meta = %+v", res)
	}
	if res.CityID == nil || *res.CityID != 77 {
		t.Fatalf("city = %v", res.CityID)
	}
	if len(res.Shops) != 3 {
		t.Fatalf("want 3 decodable shops, got %d: %+v", len(res.Shops), res.Shops)
	}
	s := res.Shops[0]
	if s.ID != 101 || s.Username != "alatishop" || s.ProfileURL != "https://olx.ba/profil/alatishop" || s.Package != "Platinum" {
		t.Fatalf("shop = %+v", s)
	}
	if s.CoverImage != "" || s.Avatar != "https://cdn.example/a.jpg" {
		t.Fatalf("urls = %q %q", s.Avatar, s.CoverImage)
	}
	if s.ListingCount == nil || *s.ListingCount != 1500 || s.PackageID == nil || *s.PackageID != 4 {
		t.Fatalf("counts = %+v", s)
	}
	if s.PhoneEmailVerified == nil || !*s.PhoneEmailVerified || s.AddressVerified == nil || !*s.AddressVerified ||
		s.RegisteredMerchant == nil || *s.RegisteredMerchant {
		t.Fatalf("flags = %+v", s)
	}
	if s.YearsOnPik == nil || *s.YearsOnPik != 14 || s.CompletedDeliveries == nil || *s.CompletedDeliveries != 20 || len(s.Badges) != 5 {
		t.Fatalf("badges = %+v", s)
	}
	if s.CityID == nil || *s.CityID != 77 {
		t.Fatalf("shop city = %v", s.CityID)
	}
	zero := res.Shops[1]
	if strings.ContainsRune(zero.Username, 0x1b) || zero.ListingCount == nil || *zero.ListingCount != 0 {
		t.Fatalf("zero-count shop = %+v", zero)
	}
	if zero.PhoneEmailVerified == nil || *zero.PhoneEmailVerified || zero.Badges == nil || len(zero.Badges) != 0 {
		t.Fatalf("empty medals = %+v", zero)
	}
	quiet := res.Shops[2]
	if quiet.ListingCount != nil || quiet.PhoneEmailVerified != nil || quiet.Badges == nil {
		t.Fatalf("no-medal shop = %+v", quiet)
	}

	empty, err := client.SearchShops(ctx, domain.ShopSearchQuery{Query: "nema"})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Shops) != 0 || empty.Shops == nil || empty.Total == nil || *empty.Total != 0 || empty.HasMore {
		t.Fatalf("empty = %+v", empty)
	}

	past, err := client.SearchShops(ctx, domain.ShopSearchQuery{Query: "kraj", Page: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(past.Shops) != 0 || past.HasMore || past.Warning != "page 5 is past last page 2" {
		t.Fatalf("past = %+v", past)
	}

	dir, err := client.SearchShops(ctx, domain.ShopSearchQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if got := lastURI.Load().(string); got != "/shops?page=1" {
		t.Fatalf("directory request = %q", got)
	}
	if dir.Mode != domain.ShopModeDirectory || len(dir.Shops) != 1 || !dir.HasMore || !strings.Contains(dir.Warning, "changing order") {
		t.Fatalf("directory = %+v", dir)
	}

	_, err = client.SearchShops(ctx, domain.ShopSearchQuery{Query: "boom"})
	var apiErr *port.APIError
	if err == nil || !errors.As(err, &apiErr) {
		t.Fatalf("want wrapped APIError, got %v", err)
	}

	before := hits.Load()
	for _, bad := range []domain.ShopSearchQuery{
		{CityID: 77},
		{Query: "x", CityID: -1},
		{Query: "x", Page: -1},
		{Query: "x", Page: domain.MaxShopsPage + 1},
		{Query: strings.Repeat("a", domain.MaxShopQueryLength+1)},
	} {
		if _, err := client.SearchShops(ctx, bad); err == nil {
			t.Fatalf("query %+v: want error", bad)
		}
	}
	if hits.Load() != before {
		t.Fatal("validation errors must not reach the API")
	}
}
