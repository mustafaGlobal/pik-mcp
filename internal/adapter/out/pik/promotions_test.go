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
	// Two of the three entries are unreadable, so the counts stay unknown.
	if len(sched.Promotions) != 1 || sched.LastPage != nil || sched.Total != nil || sched.HasMore ||
		sched.Warning != "2 of 3 items could not be read as promotions; counts are unknown" {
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
	if len(sched2.Promotions) != 0 || sched2.Warning != "page 2 is past last page 1" || sched2.LastPage == nil || *sched2.LastPage != 1 || sched2.Total != nil {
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

// TestListPromotionsWholeListCounts pins when a list without pagination
// metadata may report counts. An empty live scheduled reply (2026-12-13) had
// no recognisable metadata, but its raw body was not captured, so only shapes
// that cannot be paginated count as complete; anything else keeps null counts.
func TestListPromotionsWholeListCounts(t *testing.T) {
	const item = `{"id":77,"listing":{"id":555,"title":"Stan"},"days":14}`
	intp := func(n int) *int { return &n }
	for _, tc := range []struct {
		name, state, body string
		promotions        int
		total, lastPage   *int
		warning           string
	}{
		{"empty array", "scheduled", `[]`, 0, intp(0), intp(1), ""},
		{"empty data", "scheduled", `{"data":[]}`, 0, intp(0), intp(1), ""},
		{"null data", "scheduled", `{"data":null}`, 0, intp(0), intp(1), ""},
		{"empty body", "scheduled", ``, 0, intp(0), intp(1), ""},
		{"null body", "scheduled", `null`, 0, intp(0), intp(1), ""},
		{"array with item", "scheduled", `[` + item + `]`, 1, intp(1), intp(1), ""},
		{"data with item", "scheduled", `{"data":[` + item + `]}`, 1, intp(1), intp(1), ""},
		{"cursor paginator", "scheduled", `{"data":[` + item + `],"next_cursor":"abc","per_page":1}`, 1, nil, nil, ""},
		{"links block", "scheduled", `{"data":[` + item + `],"links":{"next":"x"}}`, 1, nil, nil, ""},
		{"total beside data", "scheduled", `{"data":[` + item + `],"total":25}`, 1, nil, nil, ""},
		{"list under another key", "scheduled", `{"sponsores":[` + item + `]}`, 0, nil, nil,
			"1 of 1 items could not be read as promotions; counts are unknown"},
		{"message object", "scheduled", `{"message":"ok"}`, 0, nil, nil,
			"1 of 1 items could not be read as promotions; counts are unknown"},
		{"nested paginator", "scheduled", `{"data":{"data":[` + item + `],"current_page":1,"total":40}}`, 0, nil, nil,
			"1 of 1 items could not be read as promotions; counts are unknown"},
		{"unreadable entry", "scheduled", `[` + item + `,{"foo":1}]`, 1, nil, nil,
			"1 of 2 items could not be read as promotions; counts are unknown"},
		{"active without meta", "active", `[` + item + `]`, 1, nil, nil, ""},
		{"finished without meta", "finished", `{"data":[` + item + `]}`, 1, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PIK_CONFIG_DIR", t.TempDir())
			t.Setenv("PIK_TOKEN", "tok-promo")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := newSellerTestClient(srv.URL, t.TempDir(), true)

			got, err := client.ListPromotions(context.Background(), tc.state, 1)
			if err != nil {
				t.Fatal(err)
			}
			eq := func(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
			if got.Promotions == nil || len(got.Promotions) != tc.promotions || !eq(got.Total, tc.total) ||
				!eq(got.LastPage, tc.lastPage) || got.PerPage != nil || got.HasMore || got.Warning != tc.warning {
				t.Fatalf("page = %+v (total %v, last_page %v)", got, got.Total, got.LastPage)
			}
		})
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
	got := buildPromotionsPage(domain.PromotionsPage{State: "active", Promotions: []domain.Promotion{}, Page: 1}, nil, nil, false)
	if got.Promotions == nil || len(got.Promotions) != 0 {
		t.Fatalf("empty list must stay [] : %+v", got)
	}
}
