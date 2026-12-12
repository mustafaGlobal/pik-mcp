package domain

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Shop directory limits.
const (
	// MaxShopsPage bounds the page argument of a shop search.
	MaxShopsPage = 10000
	// MaxShopQueryLength bounds the shop-name query (in characters).
	MaxShopQueryLength = 100
)

// Shop search modes reported in ShopsPage.Mode.
const (
	// ShopModeSearch is a name search (GET /shops/search?q=).
	ShopModeSearch = "search"
	// ShopModeDirectory is the unfiltered PIK Shops directory (GET /shops).
	ShopModeDirectory = "directory"
)

// ShopSearchQuery selects one page of PIK Shops. Query is the shop-name text
// (PIK's shop search requires it); CityID optionally narrows a name search to
// one city. With no Query the unfiltered directory is listed instead.
type ShopSearchQuery struct {
	Query  string `json:"query,omitempty"`
	CityID int    `json:"city_id,omitempty"`
	Page   int    `json:"page"`
}

// ShopBadge is one trust medal shown on a PIK Shop card.
type ShopBadge struct {
	Type  string `json:"type"`
	Label string `json:"label,omitempty"`
	// Value is the medal's number (years on PIK, completed deliveries) when
	// the medal carries one.
	Value *int `json:"value"`
}

// Shop is one PIK Shop summary from the shop directory or shop search.
// Pointer fields are null when OLX.ba did not report the value.
type Shop struct {
	ID         int    `json:"id"`
	Username   string `json:"username"`
	ProfileURL string `json:"profile_url"`
	Avatar     string `json:"avatar,omitempty"`
	CoverImage string `json:"cover_image,omitempty"`
	// Package is the PIK Shop tier ("Bronze", "Silver", "Gold", "Platinum").
	Package   string `json:"package,omitempty"`
	PackageID *int   `json:"package_id"`
	// ListingCount is the number of active listings OLX.ba reports for the
	// shop; 0 is a real count, null means not reported.
	ListingCount *int `json:"listing_count"`
	// Badges are the shop's medals in OLX.ba order; always a list.
	Badges []ShopBadge `json:"badges"`
	// Verified flags come from the medals: phone+email verification,
	// verified postal address, and the "registered merchant" badge. They are
	// null when the item carried no medal list at all (directory mode).
	PhoneEmailVerified  *bool `json:"phone_email_verified"`
	AddressVerified     *bool `json:"address_verified"`
	RegisteredMerchant  *bool `json:"registered_merchant"`
	YearsOnPik          *int  `json:"years_on_pik"`
	CompletedDeliveries *int  `json:"completed_deliveries"`
	// CityID/City are set only when the search was narrowed to one city,
	// because the shop payloads carry no location of their own.
	CityID *int   `json:"city_id,omitempty"`
	City   string `json:"city,omitempty"`
}

// ShopsPage is one page of shop search or directory results.
type ShopsPage struct {
	Mode     string `json:"mode"`
	Query    string `json:"query,omitempty"`
	CityID   *int   `json:"city_id,omitempty"`
	City     string `json:"city,omitempty"`
	Shops    []Shop `json:"shops"`
	Page     int    `json:"page"`
	LastPage *int   `json:"last_page"`
	PerPage  *int   `json:"per_page"`
	Total    *int   `json:"total"`
	HasMore  bool   `json:"has_more"`
	Warning  string `json:"warning,omitempty"`
}

// NormalizeShopSearch trims and validates a shop search before any HTTP call.
// Page 0 means 1. A city filter needs a name query because PIK's shop search
// rejects requests without one.
func NormalizeShopSearch(q ShopSearchQuery) (ShopSearchQuery, error) {
	q.Query = strings.Join(strings.Fields(cleanShopQuery(q.Query)), " ")
	if utf8.RuneCountInString(q.Query) > MaxShopQueryLength {
		return q, fmt.Errorf("shop query is too long: %d characters (max %d)", utf8.RuneCountInString(q.Query), MaxShopQueryLength)
	}
	if q.CityID < 0 {
		return q, fmt.Errorf("invalid city id %d: must be positive", q.CityID)
	}
	if q.CityID > 0 && q.Query == "" {
		return q, fmt.Errorf("a city filter needs a shop name query: PIK's shop search requires a name")
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Page < 0 || q.Page > MaxShopsPage {
		return q, fmt.Errorf("invalid page %d: must be between 1 and %d", q.Page, MaxShopsPage)
	}
	return q, nil
}

func cleanShopQuery(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, s)
}
