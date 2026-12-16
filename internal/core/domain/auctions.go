package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
)

// OLX.ba auctions ("Aukcije").
//
// An auction is an ordinary listing sold by bidding: it has a start price, an
// optional hidden reserve ("minimalna cijena"), an optional buy-now price
// ("Kupi odmah") and an end time. Bidding is manual: every bid is submitted
// by the bidder, the site shows the minimum next bid, and a bid in the last
// three minutes extends the end by three minutes ("fer završetak"). The first
// bid on an auction reserves a participation fee in PIK credits (the
// auction page shows the amount), refunded when the bidder does not win. OLX.ba states
// that every bid is binding ("Svaka dostavljena ponuda na aukciji je
// obavezujuća").
//
// Pointer fields are nil when OLX.ba did not report the value; the API shape
// of auctions has not been verified live, so callers must treat nil as
// "unknown", never as zero.

// Bid amount limits. MaxBidAmount is only an absolute ceiling; the real
// guard against a typo (or an LLM hallucination) is MaxBidJump, applied
// against the auction's own prices in CheckAgainst.
const (
	MaxBidAmount = MaxOfferPrice
	MinBidAmount = 1.0
	// MaxBidJump is how many times the auction's highest known price a bid
	// may be. Bidding is manual, so the amount sent is the amount owed.
	MaxBidJump = 3.0
)

// ErrBidOutcomeUnknown marks a bid request whose result is unknown: the
// request may have reached OLX.ba before the connection failed. Do not
// retry it before checking the auction's bid history or list_my_bids.
var ErrBidOutcomeUnknown = errors.New("the bid outcome is unknown; it may have been placed, so check the auction before trying again")

// Auction is the bidding state of one auction listing.
type Auction struct {
	ListingID int `json:"listing_id"`
	// IsAuction is true when the payload carried auction data, false when
	// OLX.ba says the listing is not an auction, nil when unclear.
	IsAuction *bool  `json:"is_auction"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	// Status is "active", "upcoming", "ended", or "" when OLX.ba gave no
	// usable signal; RawStatus keeps the OLX.ba label.
	Status    string `json:"status,omitempty"`
	RawStatus string `json:"raw_status,omitempty"`
	// CurrentBid is the highest bid so far ("Trenutna ponuda"); nil before
	// the first bid or when unknown.
	CurrentBid  *float64 `json:"current_bid"`
	StartPrice  *float64 `json:"start_price"`
	BuyNowPrice *float64 `json:"buy_now_price"`
	// MinNextBid is the smallest bid OLX.ba accepts next, when it reports
	// one. The increment rules are not published, so it is never computed.
	MinNextBid   *float64 `json:"min_next_bid"`
	ReserveMet   *bool    `json:"reserve_met"`
	BidCount     *int     `json:"bid_count"`
	BidderCount  *int     `json:"bidder_count"`
	WatcherCount *int     `json:"watcher_count"`
	StartsAt     string   `json:"starts_at,omitempty"`
	EndsAt       string   `json:"ends_at,omitempty"`
	// ListingStatus is the listing's own status label (active, finished,
	// hidden...) when OLX.ba reports one beside the auction data; Available
	// is the listing's availability flag. Both can veto a bid.
	ListingStatus string `json:"listing_status,omitempty"`
	Available     *bool  `json:"available,omitempty"`
	// ParticipationCredits is the PIK credit fee reserved by the first bid.
	ParticipationCredits *int `json:"participation_credits"`
	// Bids is the bid history ("Historija ponuda") in the order OLX.ba
	// returns it, with bidder names masked by OLX.ba. Only GetAuction fills
	// it.
	Bids     []Bid    `json:"bids,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// Bid is one entry of an auction's bid history.
type Bid struct {
	ID        int      `json:"id,omitempty"`
	Amount    *float64 `json:"amount"`
	Bidder    string   `json:"bidder,omitempty"`
	Mine      *bool    `json:"mine,omitempty"`
	CreatedAt string   `json:"created_at,omitempty"`
}

// Auction status values.
const (
	AuctionStatusActive   = "active"
	AuctionStatusUpcoming = "upcoming"
	AuctionStatusEnded    = "ended"
)

// NormalizeAuctionStatus maps an OLX.ba auction status label (English or
// Bosnian) to one of the AuctionStatus* values, or "" when the label is
// unknown. It matches whole words and word stems, never substrings of other
// words, so "Neaktivna" is not active and "extended" is not ended. Callers
// that guard a binding action must treat "" as unknown, not as active.
func NormalizeAuctionStatus(raw string) string {
	words := statusWords(raw)
	if len(words) == 0 {
		return ""
	}
	has := func(stems ...string) bool {
		for _, w := range words {
			for _, st := range stems {
				if strings.HasPrefix(w, st) {
					return true
				}
			}
		}
		return false
	}
	// "not started", "nije počela", "non-active": a negation decides alone.
	for i, w := range words {
		if w == "not" || w == "nije" || w == "non" {
			if i+1 < len(words) && (strings.HasPrefix(words[i+1], "start") || strings.HasPrefix(words[i+1], "poc") || strings.HasPrefix(words[i+1], "begun")) {
				return AuctionStatusUpcoming
			}
			return ""
		}
	}
	switch {
	// Negated or paused forms first: "inactive", "Neaktivna", "deaktivirana",
	// "Nezavršena", "suspended", "paused" are not a usable state.
	case has("inactiv", "neaktiv", "deaktiv", "nezavrs", "suspend", "pause", "pauzir", "draft", "skica", "hidden", "sakriv"):
		return ""
	// "Završava uskoro", "Ističe uskoro", "ending soon", "extended" (the
	// three-minute fair ending) are still running.
	case has("zavrsava", "istice", "ending", "extend", "produz"):
		return AuctionStatusActive
	case has("ended", "finish", "closed", "complete", "expired", "cancel", "sold", "zavrsen", "istekl", "prodan", "prodat", "zatvoren", "otkazan", "ponisten", "okoncan"):
		return AuctionStatusEnded
	case len(words) == 1 && (words[0] == "end" || words[0] == "kraj"):
		return AuctionStatusEnded
	case has("upcoming", "scheduled", "zakazan", "najav", "pocinje", "uskoro") || (has("pending") && len(words) == 1):
		return AuctionStatusUpcoming
	case has("active", "aktivn", "aktivan", "live", "running", "open", "otvoren", "toku", "tijeku", "ongoing"):
		return AuctionStatusActive
	}
	return ""
}

// statusWords lower-cases and folds raw, then splits it into letter runs.
func statusWords(raw string) []string {
	return strings.FieldsFunc(foldBosnian(strings.TrimSpace(raw)), func(r rune) bool { return !unicode.IsLetter(r) })
}

// listingStatusBlocksBid reports whether a listing's own status label rules
// out bidding (finished, sold, expired, hidden, inactive, draft, deleted).
func listingStatusBlocksBid(raw string) bool {
	if NormalizeAuctionStatus(raw) == AuctionStatusEnded {
		return true
	}
	for _, w := range statusWords(raw) {
		for _, st := range []string{"inactiv", "neaktiv", "deaktiv", "hidden", "sakriv", "draft", "skica", "delet", "obrisan", "expired", "isteka", "istekl", "blocked", "blokiran", "rejected", "odbijen"} {
			if strings.HasPrefix(w, st) {
				return true
			}
		}
	}
	return false
}

// AuctionSearchQuery mirrors the filters of the olx.ba/aukcije page.
type AuctionSearchQuery struct {
	Page       int   `json:"page"`
	CategoryID int   `json:"category_id,omitempty"`
	HasBids    *bool `json:"has_bids,omitempty"`
	ReserveMet bool  `json:"reserve_met,omitempty"`
	BuyNow     bool  `json:"buy_now,omitempty"`
	Upcoming   bool  `json:"upcoming,omitempty"`
	Newest     bool  `json:"newest,omitempty"`
}

// NormalizeAuctionSearch validates q and applies defaults.
func NormalizeAuctionSearch(q AuctionSearchQuery) (AuctionSearchQuery, error) {
	if q.Page < 0 {
		return q, fmt.Errorf("page must not be negative")
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.CategoryID < 0 {
		return q, fmt.Errorf("category_id must not be negative")
	}
	return q, nil
}

// AuctionsPage is one page of auction search results.
type AuctionsPage struct {
	Query    AuctionSearchQuery `json:"query"`
	Auctions []Auction          `json:"auctions"`
	Page     int                `json:"page"`
	LastPage *int               `json:"last_page"`
	Total    *int               `json:"total"`
	Warnings []string           `json:"warnings,omitempty"`
}

// MyBid is one auction the authenticated user has bid on.
type MyBid struct {
	ListingID  int      `json:"listing_id"`
	Title      string   `json:"title,omitempty"`
	MyBid      *float64 `json:"my_bid"`
	CurrentBid *float64 `json:"current_bid"`
	// Leading is true when the user's bid is the highest, when known.
	Leading   *bool  `json:"leading"`
	Status    string `json:"status,omitempty"`
	RawStatus string `json:"raw_status,omitempty"`
	EndsAt    string `json:"ends_at,omitempty"`
	BidAt     string `json:"bid_at,omitempty"`
}

// MyBidsPage is one page of the user's bids.
type MyBidsPage struct {
	Bids     []MyBid  `json:"bids"`
	Page     int      `json:"page"`
	LastPage *int     `json:"last_page"`
	Total    *int     `json:"total"`
	Warnings []string `json:"warnings,omitempty"`
}

// PlaceBidInput is one binding auction bid.
type PlaceBidInput struct {
	ListingID int     `json:"listing_id"`
	Amount    float64 `json:"amount"`
}

// Validate checks the input without any knowledge of the auction.
func (in PlaceBidInput) Validate() error {
	if in.ListingID <= 0 {
		return fmt.Errorf("listing_id must be positive")
	}
	if math.IsNaN(in.Amount) || math.IsInf(in.Amount, 0) || in.Amount <= 0 {
		return fmt.Errorf("amount must be a positive number of KM (got %v)", in.Amount)
	}
	if in.Amount < MinBidAmount {
		return fmt.Errorf("amount must be at least %.0f KM (got %v)", MinBidAmount, in.Amount)
	}
	if in.Amount > MaxBidAmount {
		return fmt.Errorf("amount must not exceed %d KM (got %v)", MaxBidAmount, in.Amount)
	}
	// KM has two decimals; refuse more so the amount shown is the amount sent.
	if cents := in.Amount * 100; math.Abs(cents-math.Round(cents)) > 1e-6 {
		return fmt.Errorf("amount must have at most 2 decimals (got %v)", in.Amount)
	}
	return nil
}

// CheckAgainst refuses a bid unless the auction's freshly read state shows
// it can go through. It fails closed, because a bid is binding:
//   - the listing must be confirmed as an auction, with the same listing ID;
//   - the listing itself must not be finished, hidden or unavailable;
//   - the auction must show it is running: status active, or an end time in
//     the future; an ended, upcoming or unrecognised status refuses, and so
//     does a start time in the future;
//   - at least one price must be known (minimum next bid, current bid or
//     start price), and the amount must clear every known one;
//   - the amount must stay below the buy-now price and within MaxBidJump
//     times the highest known price.
func (in PlaceBidInput) CheckAgainst(a Auction, now time.Time) error {
	id := in.ListingID
	if a.IsAuction == nil || !*a.IsAuction {
		return fmt.Errorf("could not confirm that listing #%d is an auction, so no bid was sent", id)
	}
	if a.ListingID != 0 && a.ListingID != id {
		return fmt.Errorf("OLX.ba returned listing #%d when asked for #%d, so no bid was sent", a.ListingID, id)
	}
	if a.Available != nil && !*a.Available {
		return fmt.Errorf("listing #%d is not available, so no bid was sent", id)
	}
	if a.ListingStatus != "" && listingStatusBlocksBid(a.ListingStatus) {
		return fmt.Errorf("listing #%d has status %q, so no bid was sent", id, a.ListingStatus)
	}
	switch a.Status {
	case AuctionStatusEnded:
		return fmt.Errorf("auction #%d has ended", id)
	case AuctionStatusUpcoming:
		return fmt.Errorf("auction #%d has not started yet", id)
	case "":
		if a.RawStatus != "" {
			return fmt.Errorf("auction #%d has status %q, which pik-mcp does not recognise, so no bid was sent", id, a.RawStatus)
		}
	}
	if start, ok := parseRFC3339(a.StartsAt); ok && start.After(now) {
		return fmt.Errorf("auction #%d has not started yet (starts %s)", id, a.StartsAt)
	}
	end, hasEnd := parseRFC3339(a.EndsAt)
	if hasEnd && !end.After(now) {
		return fmt.Errorf("auction #%d ended at %s", id, a.EndsAt)
	}
	if a.Status != AuctionStatusActive && !hasEnd {
		return fmt.Errorf("could not confirm that auction #%d is still running (no status or end time), so no bid was sent", id)
	}

	known := false
	highest := 0.0
	note := func(v *float64) {
		if v != nil && *v > 0 {
			known = true
			highest = math.Max(highest, *v)
		}
	}
	note(a.MinNextBid)
	note(a.CurrentBid)
	note(a.StartPrice)
	if !known {
		return fmt.Errorf("could not read the current bid, minimum next bid or start price of auction #%d, so no bid was sent", id)
	}
	if a.MinNextBid != nil && in.Amount < *a.MinNextBid {
		return fmt.Errorf("bid %.2f KM is below the minimum next bid of %.2f KM", in.Amount, *a.MinNextBid)
	}
	if a.CurrentBid != nil && in.Amount <= *a.CurrentBid {
		return fmt.Errorf("bid %.2f KM must be above the current bid of %.2f KM", in.Amount, *a.CurrentBid)
	}
	if a.StartPrice != nil && in.Amount < *a.StartPrice {
		return fmt.Errorf("bid %.2f KM is below the start price of %.2f KM", in.Amount, *a.StartPrice)
	}
	if a.BuyNowPrice != nil && *a.BuyNowPrice > 0 && in.Amount >= *a.BuyNowPrice {
		return fmt.Errorf("bid %.2f KM is at or above the buy-now price of %.2f KM; use Kupi odmah on OLX.ba instead", in.Amount, *a.BuyNowPrice)
	}
	if in.Amount > highest*MaxBidJump {
		return fmt.Errorf("bid %.2f KM is more than %.0f times the auction's current price of %.2f KM; place such a bid on OLX.ba yourself if it is intended", in.Amount, MaxBidJump, highest)
	}
	return nil
}

func parseRFC3339(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// BidResult is the outcome of a placed bid.
type BidResult struct {
	ListingID int     `json:"listing_id"`
	Amount    float64 `json:"amount"`
	Message   string  `json:"message,omitempty"`
	// Auction is the state OLX.ba returned with the bid, when it did.
	Auction *Auction `json:"auction,omitempty"`
}
