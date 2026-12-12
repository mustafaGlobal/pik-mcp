package domain

import (
	"strings"
	"testing"
)

func TestNormalizeShopSearch(t *testing.T) {
	q, err := NormalizeShopSearch(ShopSearchQuery{Query: "  alati \t i\x1b  masine ", CityID: 77})
	if err != nil {
		t.Fatal(err)
	}
	if q.Query != "alati i masine" || q.Page != 1 || q.CityID != 77 {
		t.Fatalf("normalized = %+v", q)
	}
	if q, err := NormalizeShopSearch(ShopSearchQuery{}); err != nil || q.Page != 1 || q.Query != "" {
		t.Fatalf("directory = %+v, %v", q, err)
	}
	if q, err := NormalizeShopSearch(ShopSearchQuery{Query: "x", Page: MaxShopsPage}); err != nil || q.Page != MaxShopsPage {
		t.Fatalf("max page = %+v, %v", q, err)
	}
	if _, err := NormalizeShopSearch(ShopSearchQuery{Query: strings.Repeat("ž", MaxShopQueryLength)}); err != nil {
		t.Fatalf("limit counts characters, not bytes: %v", err)
	}
	for _, bad := range []ShopSearchQuery{
		{CityID: 1},
		{Query: "   ", CityID: 1},
		{Query: "x", CityID: -3},
		{Query: "x", Page: -1},
		{Query: "x", Page: MaxShopsPage + 1},
		{Query: strings.Repeat("a", MaxShopQueryLength+1)},
	} {
		if _, err := NormalizeShopSearch(bad); err == nil {
			t.Errorf("%+v: want error", bad)
		}
	}
}
