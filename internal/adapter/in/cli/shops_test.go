package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type shopsCLIStub struct {
	port.PikGateway
	last    domain.ShopSearchQuery
	calls   int
	phoneID int
	phone   domain.ListingPhone
}

func (g *shopsCLIStub) Locations(context.Context) ([]domain.Country, error) {
	return []domain.Country{{ID: 1, Name: "BiH", Cantons: []domain.Canton{{ID: 9, Name: "Kanton A"}}}}, nil
}

func (g *shopsCLIStub) Cities(context.Context, int) ([]domain.City, error) {
	return []domain.City{{ID: 77, Name: "Bijeljina"}}, nil
}

func (g *shopsCLIStub) SearchShops(_ context.Context, q domain.ShopSearchQuery) (domain.ShopsPage, error) {
	g.calls++
	g.last = q
	listings, years, last, total := 12, 4, 3, 101
	yes := true
	return domain.ShopsPage{
		Mode: domain.ShopModeSearch, Query: q.Query, Page: q.Page, LastPage: &last, Total: &total, HasMore: q.Page < last,
		Shops: []domain.Shop{{ID: 5, Username: "AlatiShop", ProfileURL: "https://olx.ba/profil/AlatiShop", Package: "Platinum", ListingCount: &listings, PhoneEmailVerified: &yes, YearsOnPik: &years}},
	}, nil
}

func (g *shopsCLIStub) RevealListingPhone(_ context.Context, id int) (domain.ListingPhone, error) {
	g.phoneID = id
	return g.phone, nil
}

var (
	_ port.PikShopsGateway = (*shopsCLIStub)(nil)
	_ port.PikPhoneGateway = (*shopsCLIStub)(nil)
)

func TestCLIShopsSearch(t *testing.T) {
	gw := &shopsCLIStub{}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "shops", "search", "alati", "za", "auto", "--city", "Bijeljina", "--page", "2", "--json"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
	if gw.last.Query != "alati za auto" || gw.last.CityID != 77 || gw.last.Page != 2 {
		t.Fatalf("query = %+v", gw.last)
	}
	var page domain.ShopsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if page.City != "Bijeljina" || len(page.Shops) != 1 || page.Shops[0].Username != "AlatiShop" {
		t.Fatalf("page = %+v", page)
	}

	// Default subcommand with args, human output.
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "shops", "alati"}, gw, &out); code != 0 {
		t.Fatalf("human exit=%d out=%s", code, out.String())
	}
	for _, want := range []string{`PIK Shops matching "alati"`, "AlatiShop", "Platinum", "12 listings", "verified phone+email", "4y on PIK", "More: --page 2"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("human output missing %q:\n%s", want, out.String())
		}
	}

	// JSONL: one shop per line.
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "shops", "search", "alati", "--jsonl"}, gw, &out); code != 0 {
		t.Fatalf("jsonl exit=%d", code)
	}
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"username":"AlatiShop"`) {
		t.Fatalf("jsonl = %q", out.String())
	}
}

func TestCLIShopsSearchRejectsBadInput(t *testing.T) {
	gw := &shopsCLIStub{}
	cases := [][]string{
		{"pik", "shops", "search", "--city", "Bijeljina"},
		{"pik", "shops", "search", "alati", "--page", "10001"},
		{"pik", "shops", "search", "alati", "--city=-3"},
	}
	for _, args := range cases {
		var out bytes.Buffer
		if code := Run(context.Background(), args, gw, &out); code == 0 {
			t.Fatalf("%v: expected failure, out=%s", args, out.String())
		}
	}
	if gw.calls != 0 {
		t.Fatalf("invalid input reached the gateway %d times", gw.calls)
	}
}

func TestCLIShowPhone(t *testing.T) {
	verified := true
	sellerID := 42
	gw := &shopsCLIStub{phone: domain.ListingPhone{ListingID: 123, SellerID: &sellerID, SellerUsername: "prodavac", Status: domain.PhoneStatusAvailable, Phone: "061 000 000", PhoneVerified: &verified}}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "show", "123", "--phone"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
	if gw.phoneID != 123 || !strings.Contains(out.String(), "061 000 000") || !strings.Contains(out.String(), "prodavac") {
		t.Fatalf("id=%d out=%s", gw.phoneID, out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "show", "https://olx.ba/artikal/123", "--phone", "--json"}, gw, &out); code != 0 {
		t.Fatalf("json exit=%d out=%s", code, out.String())
	}
	var got domain.ListingPhone
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Phone != "061 000 000" || got.Status != "available" {
		t.Fatalf("json = %s err=%v", out.String(), err)
	}

	gw.phone = domain.ListingPhone{ListingID: 123, SellerUsername: "prodavac", Status: domain.PhoneStatusHidden, Message: "the seller has turned off phone number display"}
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "show", "123", "--phone"}, gw, &out); code != 0 {
		t.Fatalf("hidden exit=%d", code)
	}
	if !strings.Contains(out.String(), "No phone number") || !strings.Contains(out.String(), "turned off") {
		t.Fatalf("hidden out=%s", out.String())
	}

	gw.phoneID = 0
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "show", "1", "2", "--phone"}, gw, &out); code == 0 || gw.phoneID != 0 {
		t.Fatalf("two IDs should fail before any call: code=%d id=%d", code, gw.phoneID)
	}
}
