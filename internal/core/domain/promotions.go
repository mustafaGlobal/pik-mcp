package domain

import (
	"fmt"
	"strings"
)

// Promotion (sponsorship, "Promocija") states.
const (
	PromotionStateActive    = "active"
	PromotionStateScheduled = "scheduled"
	PromotionStateFinished  = "finished"
)

// MaxPromotionsPage bounds the page parameter so a typo can never overflow or
// hammer the API.
const MaxPromotionsPage = 10000

// Promotion is one paid sponsorship of the authenticated user's listing.
// ID is the sponsorship record id when OLX.ba reports one separately from
// the listing; nil otherwise.
// Nullable values are pointers: nil means OLX.ba did not report the value.
// Tier is the sponsorship type (0, 1 or 2, as used by sponsor_listing), so 0
// is a real tier and not "unknown".
type Promotion struct {
	ID           *int     `json:"id"`
	State        string   `json:"state"`
	ListingID    *int     `json:"listing_id"`
	ListingTitle string   `json:"listing_title,omitempty"`
	ListingURL   string   `json:"listing_url,omitempty"`
	Tier         *int     `json:"tier"`
	TierLabel    string   `json:"tier_label,omitempty"`
	Days         *int     `json:"days"`
	RefreshEvery *int     `json:"refresh_every"`
	StartsAt     string   `json:"starts_at,omitempty"`
	EndsAt       string   `json:"ends_at,omitempty"`
	CreditCost   *float64 `json:"credit_cost"`
	AutoRenewal  *bool    `json:"auto_renewal"`
}

// PromotionsPage is one page of promotions in one state. LastPage, PerPage
// and Total are nil when OLX.ba returns no pagination metadata, except for a
// scheduled list that comes back whole (a bare array, or "data" holding an
// array with no pagination keys) and fully readable: then Total is its
// length, LastPage is 1 and PerPage stays nil. Promotions always encodes as
// an array.
type PromotionsPage struct {
	State      string      `json:"state"`
	Promotions []Promotion `json:"promotions"`
	Page       int         `json:"page"`
	LastPage   *int        `json:"last_page"`
	PerPage    *int        `json:"per_page"`
	Total      *int        `json:"total"`
	HasMore    bool        `json:"has_more"`
	Warning    string      `json:"warning,omitempty"`
}

// NormalizePromotionState validates a promotion state; "" means active.
func NormalizePromotionState(state string) (string, error) {
	switch s := strings.ToLower(strings.TrimSpace(state)); s {
	case "", PromotionStateActive:
		return PromotionStateActive, nil
	case PromotionStateScheduled, PromotionStateFinished:
		return s, nil
	default:
		return "", fmt.Errorf("invalid promotion state %q: must be 'active', 'scheduled', or 'finished'", state)
	}
}

// ValidatePromotionsPage rejects pages outside 1..MaxPromotionsPage; 0 means 1.
func ValidatePromotionsPage(page int) (int, error) {
	if page == 0 {
		return 1, nil
	}
	if page < 0 || page > MaxPromotionsPage {
		return 0, fmt.Errorf("page must be between 1 and %d (got %d)", MaxPromotionsPage, page)
	}
	return page, nil
}
