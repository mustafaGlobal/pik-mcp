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

type promotionsStubGateway struct {
	port.PikGateway
	gotState string
	gotPage  int
}

func (g *promotionsStubGateway) ListPromotions(_ context.Context, state string, page int) (domain.PromotionsPage, error) {
	g.gotState, g.gotPage = state, page
	if state == "finished" {
		return domain.PromotionsPage{State: state, Promotions: []domain.Promotion{}, Page: page}, nil
	}
	id, lid, tier, days, last, total := 9, 101, 0, 7, 2, 3
	cost, renew := 12.5, true
	return domain.PromotionsPage{
		State: state, Page: page, LastPage: &last, Total: &total, HasMore: true,
		Promotions: []domain.Promotion{{
			ID: &id, State: state, ListingID: &lid, ListingTitle: "Golf 7", Tier: &tier,
			Days: &days, EndsAt: "2026-12-20T09:00:00Z", CreditCost: &cost, AutoRenewal: &renew,
		}},
	}, nil
}

var _ port.PikPromotionsGateway = (*promotionsStubGateway)(nil)

func TestCLIPromotionsList(t *testing.T) {
	gw := &promotionsStubGateway{}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "promotions"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
	text := out.String()
	for _, want := range []string{"Active promotions (page 1/2, total 3)", "#101 | Golf 7 | type 0 | 7 days", "12.50 KM", "auto-renew", "More: --page 2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "promotions", "list", "--state", "scheduled", "--page", "2", "--json"}, gw, &out); code != 0 {
		t.Fatalf("json exit=%d out=%s", code, out.String())
	}
	var page domain.PromotionsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || gw.gotState != "scheduled" || gw.gotPage != 2 || len(page.Promotions) != 1 {
		t.Fatalf("json decode err=%v state=%s page=%d out=%s", err, gw.gotState, gw.gotPage, out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "promotions", "ls", "--jsonl"}, gw, &out); code != 0 || strings.Count(strings.TrimSpace(out.String()), "\n") != 0 || !strings.Contains(out.String(), `"listing_id":101`) {
		t.Fatalf("jsonl exit=%d out=%s", code, out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "promotions", "--state", "finished"}, gw, &out); code != 0 || !strings.Contains(out.String(), "No finished promotions found.") {
		t.Fatalf("empty exit=%d out=%s", code, out.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"pik", "promotions", "--state", "expired"}, gw, &out); code == 0 {
		t.Fatalf("invalid state must fail, out=%s", out.String())
	}
}

func TestCLIPromotionsRejectsBadPage(t *testing.T) {
	gw := &promotionsStubGateway{}
	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "promotions", "--page=10001"}, gw, &out); code == 0 || gw.gotPage != 0 {
		t.Fatalf("page 10001 must fail before the gateway, out=%s", out.String())
	}
}
