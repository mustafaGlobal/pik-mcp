package service

import (
	"context"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

type shopsStub struct {
	last  domain.ShopSearchQuery
	calls int
}

func (s *shopsStub) SearchAds(context.Context, domain.SearchQuery) (domain.SearchResult, error) {
	return domain.SearchResult{}, nil
}
func (s *shopsStub) Listing(context.Context, int) (domain.ListingDetail, error) {
	return domain.ListingDetail{}, nil
}
func (s *shopsStub) Categories(context.Context) ([]domain.Category, error) { return nil, nil }
func (s *shopsStub) CategoryAttributes(context.Context, int) ([]domain.CategoryAttribute, error) {
	return nil, nil
}
func (s *shopsStub) Locations(context.Context) ([]domain.Country, error) {
	return []domain.Country{{ID: 1, Name: "BiH", Cantons: []domain.Canton{{ID: 9, Name: "Kanton A"}, {ID: 10, Name: "Kanton B"}}}}, nil
}
func (s *shopsStub) Cities(_ context.Context, cantonID int) ([]domain.City, error) {
	if cantonID == 9 {
		return []domain.City{{ID: 77, Name: "Bijeljina"}, {ID: 5, Name: "Novi Grad"}}, nil
	}
	return []domain.City{{ID: 6, Name: "Novi Grad"}, {ID: 8, Name: "Grad"}}, nil
}
func (s *shopsStub) Brands(context.Context, int) ([]domain.Brand, domain.BrandMeta, error) {
	return nil, domain.BrandMeta{}, nil
}
func (s *shopsStub) Models(context.Context, int, int) ([]domain.Model, error) { return nil, nil }
func (s *shopsStub) SearchShops(_ context.Context, q domain.ShopSearchQuery) (domain.ShopsPage, error) {
	s.calls++
	s.last = q
	return domain.ShopsPage{Mode: domain.ShopModeSearch, Query: q.Query, Page: q.Page, Shops: []domain.Shop{{ID: 1, Username: "a"}}}, nil
}

func TestSearchShopsService(t *testing.T) {
	ctx := context.Background()
	gw := &shopsStub{}
	res, err := SearchShops(ctx, gw, "alati", "bijeljina", 0)
	if err != nil {
		t.Fatal(err)
	}
	if gw.last.CityID != 77 || gw.last.Page != 1 || res.City != "Bijeljina" || res.Shops[0].City != "Bijeljina" {
		t.Fatalf("query = %+v, res = %+v", gw.last, res)
	}
	if _, err := SearchShops(ctx, gw, "alati", "77", 2); err != nil || gw.last.CityID != 77 || gw.last.Page != 2 {
		t.Fatalf("numeric city: %+v %v", gw.last, err)
	}
	if res, err := SearchShops(ctx, gw, "alati", "999", 1); err != nil || gw.last.CityID != 999 || res.City != "" {
		t.Fatalf("unknown numeric city keeps the id: %+v %v", gw.last, err)
	}

	_, err = SearchShops(ctx, gw, "alati", "Novi Grad", 1)
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("want ambiguous error, got %v", err)
	}
	// "Grad" must not match "Novi Grad" or "Bijeljina" by substring.
	if _, err := SearchShops(ctx, gw, "alati", "Grad", 1); err != nil || gw.last.CityID != 8 {
		t.Fatalf("whole-name match: %+v %v", gw.last, err)
	}
	calls := gw.calls
	for _, tc := range []struct{ q, city string }{{"alati", "Nepostojeci"}, {"", "Bijeljina"}, {"alati", "-4"}, {"alati", "0"}} {
		if _, err := SearchShops(ctx, gw, tc.q, tc.city, 1); err == nil {
			t.Errorf("%+v: want error", tc)
		}
	}
	if gw.calls != calls {
		t.Fatal("invalid input must not reach the gateway")
	}
}
