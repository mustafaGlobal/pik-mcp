package domain

import (
	"math"
	"strings"
	"testing"
	"time"
)

func fp(v float64) *float64 { return &v }

func TestPlaceBidInputValidate(t *testing.T) {
	for _, tc := range []struct {
		in   PlaceBidInput
		want string
	}{
		{PlaceBidInput{ListingID: 0, Amount: 10}, "listing_id"},
		{PlaceBidInput{ListingID: 1, Amount: 0}, "positive"},
		{PlaceBidInput{ListingID: 1, Amount: -5}, "positive"},
		{PlaceBidInput{ListingID: 1, Amount: math.NaN()}, "positive"},
		{PlaceBidInput{ListingID: 1, Amount: math.Inf(1)}, "positive"},
		{PlaceBidInput{ListingID: 1, Amount: MaxBidAmount + 1}, "exceed"},
		{PlaceBidInput{ListingID: 1, Amount: 1e-7}, "at least"},
		{PlaceBidInput{ListingID: 1, Amount: 0.5}, "at least"},
		{PlaceBidInput{ListingID: 1, Amount: 150.005}, "2 decimals"},
	} {
		err := tc.in.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: want error containing %q, got %v", tc.in, tc.want, err)
		}
	}
	for _, amount := range []float64{12.5, 1, 150.05, 0.1 + 0.2 + 99.7} {
		if err := (PlaceBidInput{ListingID: 1, Amount: amount}).Validate(); err != nil {
			t.Fatalf("valid amount %v rejected: %v", amount, err)
		}
	}
}

func TestPlaceBidCheckAgainst(t *testing.T) {
	yes, no := true, false
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Minute).Format(time.RFC3339)
	in := PlaceBidInput{ListingID: 7, Amount: 100}
	// live is a running auction with only an end time; prices are added per case.
	live := func(mod func(*Auction)) Auction {
		a := Auction{ListingID: 7, IsAuction: &yes, EndsAt: future}
		mod(&a)
		return a
	}
	for _, tc := range []struct {
		name string
		a    Auction
		want string // "" = allowed
	}{
		{"unknown listing", Auction{}, "could not confirm"},
		{"not an auction", Auction{IsAuction: &no}, "could not confirm"},
		{"other listing returned", live(func(a *Auction) { a.ListingID = 12345; a.CurrentBid = fp(90) }), "returned listing #12345"},
		{"listing unavailable", live(func(a *Auction) { a.Available = &no; a.CurrentBid = fp(90) }), "not available"},
		{"listing finished", live(func(a *Auction) { a.ListingStatus = "finished"; a.CurrentBid = fp(90) }), "has status"},
		{"listing hidden", live(func(a *Auction) { a.ListingStatus = "Sakriven"; a.CurrentBid = fp(90) }), "has status"},
		{"listing active ok", live(func(a *Auction) { a.ListingStatus = "active"; a.CurrentBid = fp(90) }), ""},
		{"ended status", live(func(a *Auction) { a.Status = AuctionStatusEnded }), "has ended"},
		{"upcoming", live(func(a *Auction) { a.Status = AuctionStatusUpcoming }), "not started"},
		{"unrecognised status", live(func(a *Auction) { a.RawStatus = "Otkazana-x"; a.CurrentBid = fp(90) }), "does not recognise"},
		{"starts in future", live(func(a *Auction) { a.StartsAt = future; a.CurrentBid = fp(90) }), "not started"},
		{"end in past", Auction{ListingID: 7, IsAuction: &yes, EndsAt: past, CurrentBid: fp(90)}, "ended at"},
		{"no liveness signal", Auction{ListingID: 7, IsAuction: &yes, CurrentBid: fp(90)}, "still running"},
		{"garbage end time", Auction{ListingID: 7, IsAuction: &yes, EndsAt: "soon", CurrentBid: fp(90)}, "still running"},
		{"active status without end", Auction{ListingID: 7, IsAuction: &yes, Status: AuctionStatusActive, CurrentBid: fp(90)}, ""},
		{"no prices known", live(func(*Auction) {}), "could not read"},
		{"below min next", live(func(a *Auction) { a.MinNextBid = fp(105); a.CurrentBid = fp(90) }), "minimum next bid"},
		{"at min next", live(func(a *Auction) { a.MinNextBid = fp(100) }), ""},
		{"min next looks like start, current higher", live(func(a *Auction) { a.MinNextBid = fp(50); a.CurrentBid = fp(100) }), "above the current bid"},
		{"not above current", live(func(a *Auction) { a.CurrentBid = fp(100) }), "above the current bid"},
		{"above current", live(func(a *Auction) { a.CurrentBid = fp(99) }), ""},
		{"below start", live(func(a *Auction) { a.StartPrice = fp(150) }), "start price"},
		{"at buy-now", live(func(a *Auction) { a.CurrentBid = fp(90); a.BuyNowPrice = fp(100) }), "buy-now"},
		{"below buy-now", live(func(a *Auction) { a.CurrentBid = fp(90); a.BuyNowPrice = fp(101) }), ""},
		{"huge jump", live(func(a *Auction) { a.CurrentBid = fp(30) }), "times the auction"},
		{"jump at limit", live(func(a *Auction) { a.StartPrice = fp(100.0 / 3) }), ""},
	} {
		err := in.CheckAgainst(tc.a, now)
		if tc.want == "" {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want error containing %q, got %v", tc.name, tc.want, err)
		}
	}
}

func TestNormalizeAuctionStatus(t *testing.T) {
	for raw, want := range map[string]string{
		"":                "",
		"active":          AuctionStatusActive,
		"Aktivna":         AuctionStatusActive,
		"aktivan":         AuctionStatusActive,
		"U toku":          AuctionStatusActive,
		"u tijeku":        AuctionStatusActive,
		"live":            AuctionStatusActive,
		"Završava uskoro": AuctionStatusActive,
		"Ističe uskoro":   AuctionStatusActive,
		"Ending soon":     AuctionStatusActive,
		"extended":        AuctionStatusActive,
		"Završena":        AuctionStatusEnded,
		"ended":           AuctionStatusEnded,
		"end":             AuctionStatusEnded,
		"Prodano":         AuctionStatusEnded,
		"Otkazana":        AuctionStatusEnded,
		"cancelled":       AuctionStatusEnded,
		"expired":         AuctionStatusEnded,
		"Istekla":         AuctionStatusEnded,
		"Zatvorena":       AuctionStatusEnded,
		"finished":        AuctionStatusEnded,
		"Uskoro":          AuctionStatusUpcoming,
		"scheduled":       AuctionStatusUpcoming,
		"pending":         AuctionStatusUpcoming,
		"Nije počela":     AuctionStatusUpcoming,
		"Još nije počela": AuctionStatusUpcoming,
		"not_started":     AuctionStatusUpcoming,
		"Neaktivna":       "",
		"neaktivan":       "",
		"inactive":        "",
		"deaktivirana":    "",
		"Nezavršena":      "",
		"suspended":       "",
		"paused":          "",
		"not ended":       "",
		"delivered":       "",
		"nešto novo":      "",
	} {
		if got := NormalizeAuctionStatus(raw); got != want {
			t.Fatalf("NormalizeAuctionStatus(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestNormalizeAuctionSearch(t *testing.T) {
	q, err := NormalizeAuctionSearch(AuctionSearchQuery{})
	if err != nil || q.Page != 1 {
		t.Fatalf("default page: %+v %v", q, err)
	}
	if _, err := NormalizeAuctionSearch(AuctionSearchQuery{Page: -1}); err == nil {
		t.Fatal("negative page must fail")
	}
	if _, err := NormalizeAuctionSearch(AuctionSearchQuery{CategoryID: -3}); err == nil {
		t.Fatal("negative category must fail")
	}
}
