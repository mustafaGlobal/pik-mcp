package pik

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestSearchAuctionsSendsFiltersAndDecodes(t *testing.T) {
	var gotQuery string
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auctions" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"data":[
			{"id":81832290,"title":"Iphone 13\u001b[2J","auction":{"current_bid":"1.234,50 KM","start_price":50,"buy_now_price":null,"bids_count":13,"bidders_count":11,"watchers_count":16,"reserve_met":1,"ends_at":"2026-12-18 09:53:00","status":"Aktivna"}},
			{"id":2,"title":"Flat","current_price":10,"end_date":1797000000,"reserve_met":false},
			{"title":"no id"}
		],"meta":{"current_page":2,"last_page":5,"per_page":20,"total":93}}`)
	})
	yes := true
	page, err := c.SearchAuctions(context.Background(), domain.AuctionSearchQuery{Page: 2, CategoryID: 17, HasBids: &yes, ReserveMet: true, BuyNow: true, Upcoming: true, Newest: true})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for _, want := range []string{"page=2", "category_id=17", "has_bids=1", "reserve_met=1", "buy_now=1", "upcoming=1", "najnovije=1"} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query %q missing %q", gotQuery, want)
		}
	}
	if len(page.Auctions) != 2 || page.Page != 2 || page.LastPage == nil || *page.LastPage != 5 || page.Total == nil || *page.Total != 93 || len(page.Warnings) != 1 {
		t.Fatalf("unexpected page: %+v", page)
	}
	a := page.Auctions[0]
	if a.ListingID != 81832290 || a.Title != "Iphone 13[2J" || a.URL != "https://olx.ba/artikal/81832290" {
		t.Fatalf("identity not decoded/sanitized: %+v", a)
	}
	if a.CurrentBid == nil || *a.CurrentBid != 1234.5 || a.StartPrice == nil || *a.StartPrice != 50 || a.BuyNowPrice != nil {
		t.Fatalf("prices: %+v", a)
	}
	if a.BidCount == nil || *a.BidCount != 13 || a.BidderCount == nil || *a.BidderCount != 11 || a.WatcherCount == nil || *a.WatcherCount != 16 {
		t.Fatalf("counts: %+v", a)
	}
	if a.ReserveMet == nil || !*a.ReserveMet || a.EndsAt != "2026-12-18T08:53:00Z" || a.Status != domain.AuctionStatusActive || a.IsAuction == nil || !*a.IsAuction {
		t.Fatalf("state: %+v", a)
	}
	b := page.Auctions[1]
	if b.CurrentBid == nil || *b.CurrentBid != 10 || b.EndsAt == "" || b.ReserveMet == nil || *b.ReserveMet || b.IsAuction == nil || !*b.IsAuction {
		t.Fatalf("flat auction: %+v", b)
	}

	if _, err := c.SearchAuctions(context.Background(), domain.AuctionSearchQuery{Page: -1}); err == nil {
		t.Fatal("negative page must fail before any request")
	}
}

func TestGetAuctionReadsStateAndHistoryUncached(t *testing.T) {
	var detailHits atomic.Int32
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/listings/55":
			detailHits.Add(1)
			_, _ = io.WriteString(w, `{"id":55,"title":"Sat","status":"active","auction":{"current_bid":120,"min_next_bid":125,"participation_fee":20,"ends_at":"2026-12-18T09:00:00Z"}}`)
		case "/listings/55/bids":
			_, _ = io.WriteString(w, `{"data":[{"id":3,"amount":120,"user":{"username":"v***1"},"created_at":"2026-12-16 10:00:00","is_mine":true},{"id":2,"price":"100","username":"k***a"},{"foo":"bar"}]}`)
		case "/listings/56":
			_, _ = io.WriteString(w, `{"id":56,"title":"Bicikl","price":300,"status":"active"}`)
		case "/listings/57":
			_, _ = io.WriteString(w, `{"id":57,"title":"Auto","is_auction":false}`)
		case "/listings/58":
			_, _ = io.WriteString(w, `{"id":58,"listing_type":"auction","current_bid":5}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	a, err := c.GetAuction(ctx, 55)
	if err != nil {
		t.Fatalf("get 55: %v", err)
	}
	if a.CurrentBid == nil || *a.CurrentBid != 120 || a.MinNextBid == nil || *a.MinNextBid != 125 || a.ParticipationCredits == nil || *a.ParticipationCredits != 20 {
		t.Fatalf("state: %+v", a)
	}
	if a.Status != "" || a.RawStatus != "" {
		t.Fatalf("listing status must not be read as auction status: %+v", a)
	}
	if len(a.Bids) != 2 || a.Bids[0].Bidder != "v***1" || a.Bids[0].Mine == nil || !*a.Bids[0].Mine || a.Bids[0].CreatedAt != "2026-12-16T09:00:00Z" || a.Bids[1].Amount == nil || *a.Bids[1].Amount != 100 || a.Bids[1].Bidder != "k***a" {
		t.Fatalf("bids: %+v", a.Bids)
	}
	if len(a.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", a.Warnings)
	}
	if _, err := c.GetAuction(ctx, 55); err != nil || detailHits.Load() != 2 {
		t.Fatalf("auction state must not be cached: hits=%d err=%v", detailHits.Load(), err)
	}

	plain, err := c.GetAuction(ctx, 56)
	if err != nil || plain.IsAuction != nil || len(plain.Warnings) != 2 {
		t.Fatalf("plain listing must be unclear with warnings (no fields, no history): %+v %v", plain, err)
	}
	not, err := c.GetAuction(ctx, 57)
	if err != nil || not.IsAuction == nil || *not.IsAuction || len(not.Warnings) != 1 {
		t.Fatalf("explicit non-auction: %+v %v", not, err)
	}
	typed, err := c.GetAuction(ctx, 58)
	if err != nil || typed.IsAuction == nil || !*typed.IsAuction || typed.CurrentBid == nil {
		t.Fatalf("typed auction: %+v %v", typed, err)
	}
	if _, err := c.GetAuction(ctx, 0); err == nil {
		t.Fatal("listing 0 must fail")
	}
	if _, err := c.GetAuction(ctx, 99); err == nil {
		t.Fatal("missing listing must fail")
	}
}

func TestListMyBidsAndPlaceBid(t *testing.T) {
	var bidBody map[string]any
	var bidCalls atomic.Int32
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-offers" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/user/bids" && r.Method == http.MethodGet:
			if r.URL.Query().Get("page") != "1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"data":[{"id":900,"amount":"150","is_winning":true,"created_at":1796148964,"listing":{"id":55,"title":"Sat","auction":{"current_bid":150,"ends_at":"2026-12-18 09:00:00","status":"active"}}},{"id":901,"listing_id":56,"my_bid":10,"leading":false,"status":"Završena"}],"meta":{"current_page":1,"last_page":1,"total":2}}`)
		case r.URL.Path == "/listings/55/bids" && r.Method == http.MethodPost:
			bidCalls.Add(1)
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &bidBody)
			_, _ = io.WriteString(w, `{"message":"Ponuda uspješno dodana.","data":{"id":55,"auction":{"current_bid":160,"bids_count":14}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	mine, err := c.ListMyBids(ctx, 0)
	if err != nil {
		t.Fatalf("my bids: %v", err)
	}
	if len(mine.Bids) != 2 || mine.Total == nil || *mine.Total != 2 {
		t.Fatalf("my bids page: %+v", mine)
	}
	a, b := mine.Bids[0], mine.Bids[1]
	if a.ListingID != 55 || a.Title != "Sat" || a.MyBid == nil || *a.MyBid != 150 || a.CurrentBid == nil || *a.CurrentBid != 150 || a.Leading == nil || !*a.Leading || a.Status != domain.AuctionStatusActive || a.EndsAt != "2026-12-18T08:00:00Z" || a.BidAt == "" {
		t.Fatalf("nested my-bid row: %+v", a)
	}
	if b.ListingID != 56 || b.MyBid == nil || *b.MyBid != 10 || b.Leading == nil || *b.Leading || b.Status != domain.AuctionStatusEnded {
		t.Fatalf("flat my-bid row (must use listing_id, not the row id): %+v", b)
	}

	if _, err := c.PlaceBid(ctx, domain.PlaceBidInput{ListingID: 55, Amount: -1}); err == nil || bidCalls.Load() != 0 {
		t.Fatal("invalid bid must fail before any request")
	}
	res, err := c.PlaceBid(ctx, domain.PlaceBidInput{ListingID: 55, Amount: 160})
	if err != nil {
		t.Fatalf("place bid: %v", err)
	}
	if bidBody["amount"] != 160.0 || len(bidBody) != 1 {
		t.Fatalf("bid body: %v", bidBody)
	}
	if res.ListingID != 55 || res.Amount != 160 || res.Message != "Ponuda uspješno dodana." || res.Auction == nil || res.Auction.BidCount == nil || *res.Auction.BidCount != 14 {
		t.Fatalf("bid result: %+v", res)
	}
}

func TestDecodeAuctionFlagIsStrict(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string // "yes", "no" or "nil"
	}{
		{"discounted plain listing", `{"id":56,"price":100,"current_price":90}`, "nil"},
		{"listing expiry date", `{"id":56,"price":100,"end_date":"2026-12-30 10:00:00"}`, "nil"},
		{"empty nested auction", `{"id":56,"status":"finished","auction":{}}`, "nil"},
		{"disabled nested auction", `{"id":56,"auction":{"enabled":false,"current_bid":10}}`, "no"},
		{"non-auction type", `{"id":56,"type":"non_auction","current_bid":10}`, "yes"},
		{"explicit flag", `{"id":56,"is_auction":false,"current_bid":10}`, "no"},
		{"auction false", `{"id":56,"auction":false}`, "no"},
		{"strong flat key", `{"id":56,"current_bid":10}`, "yes"},
		{"nested with value", `{"id":56,"auction":{"ends_at":"2026-12-30 10:00:00"}}`, "yes"},
	} {
		a, _ := decodeAuction(json.RawMessage(tc.body), 0)
		got := "nil"
		if a.IsAuction != nil {
			got = map[bool]string{true: "yes", false: "no"}[*a.IsAuction]
		}
		if got != tc.want {
			t.Fatalf("%s: is_auction = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestDecodeAuctionEdgeShapes(t *testing.T) {
	// A stray "data" key on an item must not wipe it.
	a, ok := decodeAuction(json.RawMessage(`{"id":56,"data":{"foo":1},"auction":{"current_bid":3}}`), 0)
	if !ok || a.ListingID != 56 || a.CurrentBid == nil || *a.CurrentBid != 3 {
		t.Fatalf("stray data key: %+v", a)
	}
	// "bids" as the history array counts its entries.
	a, _ = decodeAuction(json.RawMessage(`{"id":5,"auction":{"bids":[{"amount":1},{"amount":2}]}}`), 0)
	if a.BidCount == nil || *a.BidCount != 2 {
		t.Fatalf("bids array count: %+v", a.BidCount)
	}
	// The listing's own status and availability are kept to veto a bid.
	a, _ = decodeAuction(json.RawMessage(`{"id":5,"status":"finished","available":false,"current_bid":10}`), 0)
	if a.ListingStatus != "finished" || a.Available == nil || *a.Available || a.Status != "" {
		t.Fatalf("listing status: %+v", a)
	}
}

func TestDecodeMyBidIDsAndAmounts(t *testing.T) {
	for _, tc := range []struct {
		body      string
		listingID int
		myBid     *float64
		status    string
		ok        bool
	}{
		{`{"id":900,"amount":150,"auction":{"listing_id":55,"current_bid":150}}`, 55, fp(150), "", true},
		{`{"id":900,"amount":150,"auction_id":12}`, 0, fp(150), "", false},
		{`{"id":55,"price":300,"current_bid":150,"title":"Sat"}`, 55, nil, "", true},
		{`{"id":900,"listing_id":55,"amount":10,"status":"pending"}`, 55, fp(10), "", true},
		{`{"id":900,"amount":10,"status":"Završena","listing":{"id":55,"title":"Sat"}}`, 55, fp(10), "", true},
	} {
		b, ok := decodeMyBid(json.RawMessage(tc.body))
		if ok != tc.ok || b.ListingID != tc.listingID || (tc.myBid == nil) != (b.MyBid == nil) || (tc.myBid != nil && *b.MyBid != *tc.myBid) || b.Status != tc.status {
			t.Fatalf("%s: got ok=%v %+v", tc.body, ok, b)
		}
	}
}

func TestDecodeBidsNeedsAList(t *testing.T) {
	if _, err := decodeBids([]byte(`{"id":55,"price":300}`)); err == nil {
		t.Fatal("a bare listing object must not decode as a bid history")
	}
	bids, err := decodeBids([]byte(`{"data":[{"id":1,"amount":"1,234.50","username":"","bidder":"k***a"},{"id":55,"title":"listing","price":3}]}`))
	if err != nil || len(bids) != 1 || bids[0].Amount == nil || *bids[0].Amount != 1234.5 || bids[0].Bidder != "k***a" {
		t.Fatalf("bids: %+v %v", bids, err)
	}
	bids, err = decodeBids([]byte(`null`))
	if err != nil || len(bids) != 0 {
		t.Fatalf("null history: %+v %v", bids, err)
	}
}

func TestAuctionPagesWithoutTotal(t *testing.T) {
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = io.WriteString(w, `{"data":[{"id":1,"auction":{"current_bid":5}}],"meta":{"current_page":1,"per_page":20}}`)
		case "9":
			_, _ = io.WriteString(w, `{"data":[],"meta":{"current_page":9,"last_page":3,"total":41}}`)
		default:
			_, _ = io.WriteString(w, `[{"id":1,"auction":{"current_bid":5}}]`)
		}
	})
	ctx := context.Background()
	p, err := c.SearchAuctions(ctx, domain.AuctionSearchQuery{Page: 1})
	if err != nil || p.Total != nil || len(p.Auctions) != 1 {
		t.Fatalf("missing total must stay unknown: %+v %v", p, err)
	}
	p, err = c.SearchAuctions(ctx, domain.AuctionSearchQuery{Page: 9})
	if err != nil || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "past last page 3") {
		t.Fatalf("page past last: %+v %v", p, err)
	}
	p, err = c.SearchAuctions(ctx, domain.AuctionSearchQuery{Page: 2})
	if err != nil || len(p.Auctions) != 0 || len(p.Warnings) != 1 {
		t.Fatalf("no meta, page 2 must not repeat page 1: %+v %v", p, err)
	}
}

func TestPlaceBidOutcomes(t *testing.T) {
	var mode atomic.Value
	mode.Store("ok")
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/listings/55/bids" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch mode.Load() {
		case "refused":
			_, _ = io.WriteString(w, `{"success":false,"message":"Ponuda je preniska."}`)
		case "drop":
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		case "422":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"bad"}`)
		default:
			_, _ = io.WriteString(w, `{"data":{"id":777,"amount":160,"current_bid":160}}`)
		}
	})
	ctx := context.Background()
	in := domain.PlaceBidInput{ListingID: 55, Amount: 160}
	res, err := c.PlaceBid(ctx, in)
	if err != nil || res.Auction == nil || res.Auction.ListingID != 55 || !strings.HasSuffix(res.Auction.URL, "/55") {
		t.Fatalf("bid id must not become the listing id: %+v %v", res, err)
	}
	mode.Store("refused")
	if _, err := c.PlaceBid(ctx, in); err == nil || !strings.Contains(err.Error(), "preniska") {
		t.Fatalf("success:false must fail: %v", err)
	}
	mode.Store("drop")
	if _, err := c.PlaceBid(ctx, in); !errors.Is(err, domain.ErrBidOutcomeUnknown) {
		t.Fatalf("dropped connection must report an unknown outcome: %v", err)
	}
	mode.Store("422")
	if _, err := c.PlaceBid(ctx, in); err == nil || errors.Is(err, domain.ErrBidOutcomeUnknown) {
		t.Fatalf("an HTTP refusal is a known outcome: %v", err)
	}
	off := NewClientWithOptions(port.HTTPOptions{BaseURL: "http://127.0.0.1:1", CacheDir: t.TempDir(), Offline: true})
	if _, err := off.PlaceBid(ctx, in); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("offline bid must be refused: %v", err)
	}
}
