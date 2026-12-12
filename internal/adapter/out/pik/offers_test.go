package pik

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func newOffersTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-offers")
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClientWithOptions(port.HTTPOptions{BaseURL: srv.URL, CacheDir: t.TempDir(), NoCache: true, RPS: 100, Concurrency: 4})
}

func TestListOffersDecodesShapesTolerantly(t *testing.T) {
	bodies := map[string]string{
		"/conversations/1/offer": `{"data":{"id":9,"price":"1.234,50","status":"Na čekanju","sender":{"id":7,"username":"kupac\u001b[31m"},"listing":{"id":55,"price":1500},"created_at":"2026-12-01 10:00:00"}}`,
		"/conversations/2/offer": `{"data":[{"id":1,"amount":100,"state":{"title":"Prihvaćena"},"user_id":"8","created_at":1796148964000},{"id":2,"offer_price":"90","status":3,"listing_id":55}]}`,
		"/conversations/3/offer": `null`,
		"/conversations/4/offer": `{"data":null}`,
		"/conversations/5/offer": `{"message":"Nema ponude."}`,
		"/conversations/6/offer": `[{"id":4,"price":null,"status":"accepted","created_at":0}]`,
		"/conversations/7/offer": ``,
	}
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-offers" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		b, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, b)
	})
	ctx := context.Background()

	got, err := c.ListOffers(ctx, 1)
	if err != nil {
		t.Fatalf("list 1: %v", err)
	}
	if len(got.Offers) != 1 {
		t.Fatalf("want 1 offer, got %+v", got)
	}
	o := got.Offers[0]
	if o.ID != 9 || o.Price == nil || *o.Price != 1234.5 || o.Status != domain.OfferStatusPending || o.RawStatus != "Na čekanju" {
		t.Fatalf("unexpected offer: %+v", o)
	}
	if o.SenderID == nil || *o.SenderID != 7 || o.SenderUsername != "kupac[31m" {
		t.Fatalf("sender not decoded/sanitized: %+v", o)
	}
	if o.ListingID == nil || *o.ListingID != 55 || o.ListingPrice == nil || *o.ListingPrice != 1500 {
		t.Fatalf("listing not decoded: %+v", o)
	}
	if o.CreatedAt != "2026-12-01T09:00:00Z" {
		t.Fatalf("Sarajevo timestamp not converted to UTC: %q", o.CreatedAt)
	}
	if o.ConversationID != 1 {
		t.Fatalf("conversation id: %+v", o)
	}

	got, err = c.ListOffers(ctx, 2)
	if err != nil || len(got.Offers) != 2 {
		t.Fatalf("list 2: %+v %v", got, err)
	}
	a, b := got.Offers[0], got.Offers[1]
	if a.Price == nil || *a.Price != 100 || a.Status != domain.OfferStatusAccepted || a.SenderID == nil || *a.SenderID != 8 || a.CreatedAt != "2026-12-01T18:16:04Z" {
		t.Fatalf("alt field names not decoded: %+v", a)
	}
	if b.Price == nil || *b.Price != 90 || b.Status != domain.OfferStatusUnknown || b.RawStatus != "3" || b.ListingID == nil || *b.ListingID != 55 {
		t.Fatalf("numeric status must stay unknown with raw kept: %+v", b)
	}

	for _, id := range []int{3, 4, 5, 7} {
		got, err = c.ListOffers(ctx, id)
		if err != nil {
			t.Fatalf("list %d: %v", id, err)
		}
		if got.Offers == nil || len(got.Offers) != 0 {
			t.Fatalf("list %d: want empty non-nil slice, got %#v", id, got.Offers)
		}
		js, _ := json.Marshal(got)
		if !strings.Contains(string(js), `"offers":[]`) {
			t.Fatalf("empty offers must encode as []: %s", js)
		}
	}

	got, err = c.ListOffers(ctx, 6)
	if err != nil || len(got.Offers) != 1 {
		t.Fatalf("list 6: %+v %v", got, err)
	}
	if got.Offers[0].Price != nil || got.Offers[0].CreatedAt != "" {
		t.Fatalf("null price must stay nil and zero time must be empty: %+v", got.Offers[0])
	}
}

func TestOffersValidateLocallyBeforeHTTP(t *testing.T) {
	var calls atomic.Int32
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	ctx := context.Background()
	if _, err := c.ListOffers(ctx, 0); err == nil {
		t.Fatal("expected error for conversation 0")
	}
	if _, err := c.SendOffer(ctx, domain.CreateOfferInput{ConversationID: 1, Price: 0}); err == nil {
		t.Fatal("expected error for price 0")
	}
	if _, err := c.SendOffer(ctx, domain.CreateOfferInput{ConversationID: -1, Price: 10}); err == nil {
		t.Fatal("expected error for negative conversation")
	}
	if _, err := c.AcceptOffer(ctx, -5); err == nil {
		t.Fatal("expected error for negative conversation on accept")
	}
	if _, err := c.DeclineOffer(ctx, 0); err == nil {
		t.Fatal("expected error for zero conversation on decline")
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("invalid input must not reach HTTP, got %d calls", n)
	}
}

func TestSendAcceptDeclineOfferPayloads(t *testing.T) {
	type call struct {
		method, path string
		body         map[string]any
	}
	var calls []call
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, call{r.Method, r.URL.Path, body})
		switch r.Method {
		case http.MethodPost:
			_, _ = io.WriteString(w, `{"message":"Ponuda poslana.","data":{"id":31,"price":120.5,"status":"pending"}}`)
		case http.MethodPut:
			if body["status"] == "declined" {
				_, _ = io.WriteString(w, `{"message":"Ponuda odbijena."}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"id":31,"price":120.5,"status":"accepted"}}`)
		}
	})
	ctx := context.Background()

	sent, err := c.SendOffer(ctx, domain.CreateOfferInput{ConversationID: 12, Price: 120.5})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if sent.Action != "send" || sent.Message != "Ponuda poslana." || sent.Offer == nil || sent.Offer.ID != 31 || sent.Offer.Status != domain.OfferStatusPending {
		t.Fatalf("unexpected send result: %+v", sent)
	}
	acc, err := c.AcceptOffer(ctx, 12)
	if err != nil || acc.Offer == nil || acc.Offer.Status != domain.OfferStatusAccepted || acc.Action != "accept" {
		t.Fatalf("accept: %+v %v", acc, err)
	}
	dec, err := c.DeclineOffer(ctx, 12)
	if err != nil || dec.Offer != nil || dec.Message != "Ponuda odbijena." || dec.Action != "decline" {
		t.Fatalf("decline: %+v %v", dec, err)
	}

	if len(calls) != 3 {
		t.Fatalf("want 3 calls, got %+v", calls)
	}
	if calls[0].method != http.MethodPost || calls[0].path != "/conversations/12/offer" || calls[0].body["price"] != 120.5 {
		t.Fatalf("send payload: %+v", calls[0])
	}
	if calls[1].method != http.MethodPut || calls[1].body["status"] != "accepted" {
		t.Fatalf("accept payload: %+v", calls[1])
	}
	if calls[2].method != http.MethodPut || calls[2].body["status"] != "declined" {
		t.Fatalf("decline payload: %+v", calls[2])
	}
}

func TestSendOfferSurfacesOffersDisabledError(t *testing.T) {
	c := newOffersTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":{"type":"validation","status":422,"message":"Ponude nisu omogućene za ovaj oglas."}}`)
	})
	_, err := c.SendOffer(context.Background(), domain.CreateOfferInput{ConversationID: 3, Price: 50})
	if err == nil {
		t.Fatal("expected API error")
	}
	var apiErr *port.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("API error must be passed through wrapped, got %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "send offer in conversation 3") {
		t.Fatalf("error should name the action: %v", err)
	}
}

func TestRawFloatAndTimestampEdgeCases(t *testing.T) {
	cases := map[string]*float64{
		`null`: nil, `""`: nil, `"abc"`: nil, `12`: ptrF(12), `"12,5 KM"`: ptrF(12.5), `"1.000"`: ptrF(1000), `"12.5"`: ptrF(12.5), `"2.500,00"`: ptrF(2500),
	}
	for in, want := range cases {
		got := rawFloat(json.RawMessage(in))
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("rawFloat(%s) = %v, want %v", in, got, want)
		}
	}
	ts := map[string]string{
		`0`: "", `null`: "", `"0000-00-00 00:00:00"`: "", `"2026-07-01 12:00:00"`: "2026-07-01T10:00:00Z", `"2026-07-01T12:00:00+02:00"`: "2026-07-01T10:00:00Z", `1796148964`: "2026-12-01T18:16:04Z", `"garbage"`: "",
	}
	for in, want := range ts {
		if got := rawTimestamp(json.RawMessage(in)); got != want {
			t.Errorf("rawTimestamp(%s) = %q, want %q", in, got, want)
		}
	}
	if rawInt(json.RawMessage(`-3`)) != nil || rawInt(json.RawMessage(`"x"`)) != nil {
		t.Error("rawInt must reject negative and non-numeric values")
	}
}

func ptrF(f float64) *float64 { return &f }
