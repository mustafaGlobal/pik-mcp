package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type auctionsStubGateway struct {
	port.PikGateway
	auction    domain.Auction
	lastQuery  domain.AuctionSearchQuery
	placed     []domain.PlaceBidInput
	stateReads int
}

func (g *auctionsStubGateway) SearchAuctions(_ context.Context, q domain.AuctionSearchQuery) (domain.AuctionsPage, error) {
	g.lastQuery = q
	last := 3
	return domain.AuctionsPage{Query: q, Page: 1, LastPage: &last, Auctions: []domain.Auction{g.auction}}, nil
}

func (g *auctionsStubGateway) GetAuction(_ context.Context, id int) (domain.Auction, error) {
	g.stateReads++
	a := g.auction
	a.ListingID = id
	return a, nil
}

func (g *auctionsStubGateway) ListMyBids(_ context.Context, page int) (domain.MyBidsPage, error) {
	mine, cur, lead := 150.0, 160.0, false
	return domain.MyBidsPage{Page: page, Bids: []domain.MyBid{{ListingID: 55, Title: "Sat", MyBid: &mine, CurrentBid: &cur, Leading: &lead}}}, nil
}

func (g *auctionsStubGateway) PlaceBid(_ context.Context, in domain.PlaceBidInput) (domain.BidResult, error) {
	g.placed = append(g.placed, in)
	return domain.BidResult{ListingID: in.ListingID, Amount: in.Amount, Message: "Ponuda dodana."}, nil
}

var _ port.PikAuctionsGateway = (*auctionsStubGateway)(nil)

func newAuctionStub() *auctionsStubGateway {
	yes := true
	cur, minNext, fee, n := 120.0, 125.0, 20, 13
	return &auctionsStubGateway{auction: domain.Auction{
		ListingID: 55, Title: "Sat", IsAuction: &yes, CurrentBid: &cur, MinNextBid: &minNext,
		BidCount: &n, ParticipationCredits: &fee, EndsAt: "2026-12-18T08:53:00Z", ReserveMet: &yes,
		Bids: []domain.Bid{{Amount: &cur, Bidder: "v***1"}},
	}}
}

func TestCLIAuctionsReads(t *testing.T) {
	gw := newAuctionStub()
	code, out := runCLI(t, gw, "auctions", "list", "--has-bids", "--reserve-met", "--category", "17")
	if code != 0 || !strings.Contains(out, "#55 Sat  current 120.00 KM  13 bids  reserve met  ends 2026-12-18T08:53:00Z") || !strings.Contains(out, "use --page 2") {
		t.Fatalf("list exit=%d out=%q", code, out)
	}
	if gw.lastQuery.HasBids == nil || !*gw.lastQuery.HasBids || !gw.lastQuery.ReserveMet || gw.lastQuery.CategoryID != 17 {
		t.Fatalf("filters not passed: %+v", gw.lastQuery)
	}
	code, _ = runCLI(t, gw, "auctions", "-c", "9", "--no-bids", "--buy-now", "--upcoming", "--newest", "--page", "2")
	if q := gw.lastQuery; code != 0 || q.HasBids == nil || *q.HasBids || !q.BuyNow || !q.Upcoming || !q.Newest || q.Page != 2 || q.CategoryID != 9 {
		t.Fatalf("bare `auctions` must list with the filters passed: exit=%d %+v", code, q)
	}
	if code, _ := runCLI(t, gw, "auctions", "my-bids", "--page=-1"); code == 0 {
		t.Fatal("negative my-bids page must fail")
	}
	if code, _ := runCLI(t, gw, "auctions", "list", "--has-bids", "--no-bids"); code == 0 {
		t.Fatal("--has-bids with --no-bids must fail")
	}
	code, out = runCLI(t, gw, "aukcije", "show", "https://olx.ba/artikal/55")
	if code != 0 || !strings.Contains(out, "minimum next bid: 125.00 KM") || !strings.Contains(out, "participation fee: 20 credits") || !strings.Contains(out, "120.00 KM  v***1") {
		t.Fatalf("show exit=%d out=%q", code, out)
	}
	code, out = runCLI(t, gw, "auctions", "show", "55", "--json")
	var a domain.Auction
	if code != 0 || json.Unmarshal([]byte(out), &a) != nil || a.ListingID != 55 {
		t.Fatalf("show json exit=%d out=%q", code, out)
	}
	code, out = runCLI(t, gw, "auctions", "my-bids")
	if code != 0 || !strings.Contains(out, "#55 Sat  your bid 150.00 KM  current 160.00 KM  outbid") {
		t.Fatalf("my-bids exit=%d out=%q", code, out)
	}
}

func TestCLIAuctionsBidRequiresYesAndChecksState(t *testing.T) {
	prev := auctionNow
	auctionNow = func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { auctionNow = prev })

	gw := newAuctionStub()
	if code, out := runCLI(t, gw, "auctions", "bid", "55", "--amount", "130"); code == 0 || len(gw.placed) != 0 || gw.stateReads != 0 {
		t.Fatalf("bid without --yes must fail before any request: exit=%d out=%q", code, out)
	}
	if code, _ := runCLI(t, gw, "auctions", "bid", "55", "--amount", "0", "--yes"); code == 0 || len(gw.placed) != 0 {
		t.Fatal("bid of 0 must fail")
	}
	if code, out := runCLI(t, gw, "auctions", "bid", "55", "--amount", "121", "--yes"); code == 0 || len(gw.placed) != 0 {
		t.Fatalf("bid below minimum must fail: exit=%d out=%q", code, out)
	}
	ended := newAuctionStub()
	ended.auction.Status = domain.AuctionStatusEnded
	if code, _ := runCLI(t, ended, "auctions", "bid", "55", "--amount", "500", "--yes"); code == 0 || len(ended.placed) != 0 {
		t.Fatal("bid on an ended auction must fail")
	}
	code, out := runCLI(t, gw, "auctions", "bid", "55", "--amount", "125", "--yes")
	if code != 0 || len(gw.placed) != 1 || gw.placed[0].Amount != 125 || !strings.Contains(out, "Placed a 125.00 KM bid on auction #55 (Ponuda dodana.)") {
		t.Fatalf("bid exit=%d out=%q placed=%+v", code, out, gw.placed)
	}
}
