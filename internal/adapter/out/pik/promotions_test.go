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

func TestListPromotions(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-promo")

	var hits atomic.Int32
	var lastQuery atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastQuery.Store(r.URL.RawQuery)
		if r.Header.Get("Authorization") != "Bearer tok-promo" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user/sponsores":
			// Shape 2: listings embedding sponsor_active.
			_, _ = w.Write([]byte(`{"data":[
				{"id":101,"title":"Golf 7\u0007 TDI","sponsor_active":{"id":9,"price":"12,50","sponsored_until":"2026-12-20 10:00:00",
				 "criterias":{"type":0,"days":7,"refresh_every":"6"},"auto_renewal":1}},
				{"id":102,"title":"Bez promocije","sponsor_active":{"criterias":{"type":null}}}
			],"meta":{"current_page":1,"last_page":2,"per_page":2,"total":3}}`))
		case "/listings/sponsore/scheduled":
			// Shape 1: bare array of sponsorship records with nested listing.
			_, _ = w.Write([]byte(`[{"id":77,"listing":{"id":555,"title":"Stan"},"type":{"id":2,"title":"Premium"},
				"days":"14","starts_at":1796148964,"price":30,"auto_renewal":false},
				{"id":null,"listing":null},"garbage"]`))
		case "/user/sponsores/finished":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`{"data":[],"meta":{"current_page":1,"last_page":1,"per_page":15,"total":0}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[],"meta":{"current_page":3,"last_page":1,"per_page":15,"total":0}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	var _ port.PikPromotionsGateway = client
	ctx := context.Background()

	active, err := client.ListPromotions(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if active.State != "active" || len(active.Promotions) != 2 || !active.HasMore {
		t.Fatalf("active page = %+v", active)
	}
	if active.Total == nil || *active.Total != 3 || active.LastPage == nil || *active.LastPage != 2 {
		t.Fatalf("active meta = %+v", active)
	}
	p := active.Promotions[0]
	if p.ID == nil || *p.ID != 9 || p.ListingID == nil || *p.ListingID != 101 || p.ListingTitle != "Golf 7 TDI" {
		t.Fatalf("active promotion = %+v", p)
	}
	if p.ListingURL != "https://olx.ba/artikal/101" || p.Tier == nil || *p.Tier != 0 || p.Days == nil || *p.Days != 7 {
		t.Fatalf("active promotion fields = %+v", p)
	}
	if p.RefreshEvery == nil || *p.RefreshEvery != 6 || p.CreditCost == nil || *p.CreditCost != 12.5 {
		t.Fatalf("active promotion numbers = %+v", p)
	}
	if p.EndsAt != "2026-12-20T09:00:00Z" || p.AutoRenewal == nil || !*p.AutoRenewal {
		t.Fatalf("active promotion end/renewal = %+v", p)
	}
	if q := active.Promotions[1]; q.ID != nil || q.Tier != nil || q.CreditCost != nil || q.AutoRenewal != nil {
		t.Fatalf("null fields must stay nil: %+v", q)
	}

	sched, err := client.ListPromotions(ctx, "Scheduled", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(sched.Promotions) != 1 || sched.LastPage != nil || sched.Total != nil || sched.HasMore {
		t.Fatalf("scheduled page = %+v", sched)
	}
	s := sched.Promotions[0]
	if *s.ID != 77 || *s.ListingID != 555 || *s.Tier != 2 || s.TierLabel != "Premium" || *s.Days != 14 {
		t.Fatalf("scheduled promotion = %+v", s)
	}
	if s.StartsAt != "2026-12-01T18:16:04Z" || *s.CreditCost != 30 || *s.AutoRenewal {
		t.Fatalf("scheduled promotion times = %+v", s)
	}
	if q, _ := lastQuery.Load().(string); q != "" {
		t.Fatalf("scheduled page 1 must not send a query, got %q", q)
	}

	before := hits.Load()
	sched2, err := client.ListPromotions(ctx, "scheduled", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(sched2.Promotions) != 0 || sched2.Warning != "page 2 is past last page 1" {
		t.Fatalf("scheduled page 2 = %+v", sched2)
	}
	if hits.Load() != before+1 {
		t.Fatalf("scheduled page 2 should still ask the API once")
	}

	fin, err := client.ListPromotions(ctx, "finished", 1)
	if err != nil {
		t.Fatal(err)
	}
	if fin.Promotions == nil || len(fin.Promotions) != 0 || fin.Total == nil || *fin.Total != 0 || fin.HasMore || fin.Warning != "" {
		t.Fatalf("finished empty = %+v", fin)
	}
	past, err := client.ListPromotions(ctx, "finished", 3)
	if err != nil {
		t.Fatal(err)
	}
	if past.Warning != "page 3 is past last page 1" || len(past.Promotions) != 0 {
		t.Fatalf("finished past end = %+v", past)
	}

	before = hits.Load()
	for _, tc := range []struct {
		state string
		page  int
	}{{"expired", 1}, {"active", -1}, {"active", domain.MaxPromotionsPage + 1}} {
		if _, err := client.ListPromotions(ctx, tc.state, tc.page); err == nil {
			t.Fatalf("ListPromotions(%q, %d) must fail", tc.state, tc.page)
		}
	}
	if hits.Load() != before {
		t.Fatal("invalid input must fail before any HTTP call")
	}
}

func TestListPromotionsPassesAPIErrors(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-promo")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"Nešto nije u redu."}`))
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	_, err := client.ListPromotions(context.Background(), "finished", 1)
	var apiErr *port.APIError
	if err == nil || !errors.As(err, &apiErr) || !strings.Contains(err.Error(), "finished promotions") {
		t.Fatalf("want wrapped APIError, got %v", err)
	}
}

func TestDecodePromotionPayloadErrors(t *testing.T) {
	if _, _, err := decodeDataList([]byte(`"text"`)); err == nil {
		t.Fatal("string payload must fail")
	}
	got := buildPromotionsPage(domain.PromotionsPage{State: "active", Promotions: []domain.Promotion{}, Page: 1}, nil, nil)
	if got.Promotions == nil || len(got.Promotions) != 0 {
		t.Fatalf("empty list must stay [] : %+v", got)
	}
}
