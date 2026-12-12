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

type offersStubGateway struct {
	port.PikGateway
	offers     []domain.PriceOffer
	sent       []domain.CreateOfferInput
	accepted   []int
	declined   []int
	listCalled int
}

func (g *offersStubGateway) ListOffers(_ context.Context, conversationID int) (domain.ConversationOffers, error) {
	g.listCalled++
	offers := g.offers
	if offers == nil {
		offers = []domain.PriceOffer{}
	}
	return domain.ConversationOffers{ConversationID: conversationID, Offers: offers}, nil
}

func (g *offersStubGateway) SendOffer(_ context.Context, in domain.CreateOfferInput) (domain.OfferMutationResult, error) {
	g.sent = append(g.sent, in)
	p := in.Price
	return domain.OfferMutationResult{ConversationID: in.ConversationID, Action: "send", Message: "Ponuda poslana.", Offer: &domain.PriceOffer{ID: 3, Price: &p, Status: domain.OfferStatusPending}}, nil
}

func (g *offersStubGateway) AcceptOffer(_ context.Context, id int) (domain.OfferMutationResult, error) {
	g.accepted = append(g.accepted, id)
	return domain.OfferMutationResult{ConversationID: id, Action: "accept"}, nil
}

func (g *offersStubGateway) DeclineOffer(_ context.Context, id int) (domain.OfferMutationResult, error) {
	g.declined = append(g.declined, id)
	return domain.OfferMutationResult{ConversationID: id, Action: "decline"}, nil
}

var _ port.PikOffersGateway = (*offersStubGateway)(nil)

func runCLI(t *testing.T, gw port.PikGateway, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := Run(context.Background(), append([]string{"pik"}, args...), gw, &out)
	return code, out.String()
}

func TestCLIOffersList(t *testing.T) {
	price, ask := 120.0, 150.0
	gw := &offersStubGateway{offers: []domain.PriceOffer{{ID: 9, ConversationID: 44, Price: &price, ListingPrice: &ask, Status: domain.OfferStatusPending, RawStatus: "Na čekanju", SenderUsername: "kupac"}}}

	code, out := runCLI(t, gw, "offers", "list", "44")
	if code != 0 || !strings.Contains(out, "#9 120.00 KM  [pending (Na čekanju)]  from @kupac  (asking 150.00 KM)") {
		t.Fatalf("text list exit=%d out=%q", code, out)
	}
	code, out = runCLI(t, gw, "offers", "list", "44", "--json")
	var got domain.ConversationOffers
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got.Offers) != 1 || got.ConversationID != 44 {
		t.Fatalf("json list exit=%d out=%q", code, out)
	}
	code, out = runCLI(t, gw, "offers", "list", "44", "--jsonl")
	if code != 0 || strings.Count(strings.TrimSpace(out), "\n") != 0 || !strings.Contains(out, `"id":9`) {
		t.Fatalf("jsonl list exit=%d out=%q", code, out)
	}

	empty := &offersStubGateway{}
	code, out = runCLI(t, empty, "offers", "list", "45", "--json")
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), ""), `"offers":[]`) {
		t.Fatalf("empty json must contain offers:[] exit=%d out=%q", code, out)
	}
	code, out = runCLI(t, empty, "offers", "list", "45")
	if code != 0 || !strings.Contains(out, "No price offers in conversation #45.") {
		t.Fatalf("empty text exit=%d out=%q", code, out)
	}

	code, _ = runCLI(t, empty, "offers", "list", "0")
	if code == 0 || empty.listCalled != 2 {
		t.Fatalf("conversation 0 must fail before calling the gateway (exit=%d calls=%d)", code, empty.listCalled)
	}
}

func TestCLIOffersWritesRequireYesAndValidate(t *testing.T) {
	gw := &offersStubGateway{}

	if code, out := runCLI(t, gw, "offers", "send", "44", "--price", "120"); code == 0 || len(gw.sent) != 0 {
		t.Fatalf("send without --yes must fail: exit=%d out=%q", code, out)
	}
	if code, _ := runCLI(t, gw, "offers", "send", "44", "--price", "0", "--yes"); code == 0 || len(gw.sent) != 0 {
		t.Fatal("send with price 0 must fail")
	}
	if code, _ := runCLI(t, gw, "offers", "send", "44", "--price=-5", "--yes"); code == 0 || len(gw.sent) != 0 {
		t.Fatal("send with negative price must fail")
	}
	code, out := runCLI(t, gw, "offers", "send", "44", "--price", "120.5", "--yes")
	if code != 0 || len(gw.sent) != 1 || gw.sent[0].Price != 120.5 || !strings.Contains(out, "Sent offer in conversation #44 (Ponuda poslana.)") {
		t.Fatalf("send: exit=%d out=%q sent=%+v", code, out, gw.sent)
	}

	if code, _ := runCLI(t, gw, "offers", "accept", "44"); code == 0 || len(gw.accepted) != 0 {
		t.Fatal("accept without --yes must fail")
	}
	if code, _ := runCLI(t, gw, "offers", "decline", "44"); code == 0 || len(gw.declined) != 0 {
		t.Fatal("decline without --yes must fail")
	}
	if code, _ := runCLI(t, gw, "offers", "accept", "--yes", "--", "-1"); code == 0 || len(gw.accepted) != 0 {
		t.Fatal("accept with negative id must fail")
	}
	if code, out := runCLI(t, gw, "offers", "accept", "44", "--yes"); code != 0 || len(gw.accepted) != 1 || !strings.Contains(out, "Accepted offer in conversation #44") {
		t.Fatalf("accept: exit=%d out=%q", code, out)
	}
	if code, out := runCLI(t, gw, "offers", "reject", "44", "--yes", "--json"); code != 0 || len(gw.declined) != 1 || !strings.Contains(strings.Join(strings.Fields(out), ""), `"action":"decline"`) {
		t.Fatalf("decline: exit=%d out=%q", code, out)
	}
}
