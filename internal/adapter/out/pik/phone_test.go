package pik

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestRevealListingPhone(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-phone")
	var phoneHits atomic.Int32
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		user := func(name string, allow string) string {
			return `{"id":11,"type":"user","username":"` + name + `","phone_verified":true,"settings":{"privacy":{"allow_view_phone":` + allow + `}}}`
		}
		switch r.URL.Path {
		case "/listings/1":
			_, _ = w.Write([]byte(`{"id":1,"user":` + user("prodavac", "true") + `}`))
		case "/listings/2":
			_, _ = w.Write([]byte(`{"id":2,"user":` + user("skriveni", "false") + `}`))
		case "/listings/3":
			_, _ = w.Write([]byte(`{"id":3,"user":` + user("bezbroja", "true") + `}`))
		case "/listings/4":
			_, _ = w.Write([]byte(`{"id":4,"user":{"id":12,"username":"cudni"}}`))
		case "/listings/5":
			_, _ = w.Write([]byte(`{"id":5}`))
		case "/listings/6":
			_, _ = w.Write([]byte(`{"id":6,"user":` + user("greska", "true") + `}`))
		case "/users/prodavac/phone", "/users/bezbroja/phone", "/users/cudni/phone", "/users/greska/phone":
			phoneHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok-phone" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/users/prodavac/phone":
				_, _ = w.Write([]byte(`{"data":{"phone":" 061 / 000-000 "}}`))
			case "/users/cudni/phone":
				_, _ = w.Write([]byte(`{"phone":"pozovite me"}`))
			case "/users/greska/phone":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"status":500,"message":"x"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"type":"resource_not_found","status":404}}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	var _ port.PikPhoneGateway = client
	ctx := context.Background()

	got, err := client.RevealListingPhone(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.PhoneStatusAvailable || got.Phone != "061 / 000-000" || got.SellerUsername != "prodavac" ||
		got.SellerID == nil || *got.SellerID != 11 || got.PhoneVerified == nil || !*got.PhoneVerified {
		t.Fatalf("available = %+v", got)
	}

	before := phoneHits.Load()
	hidden, err := client.RevealListingPhone(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if hidden.Status != domain.PhoneStatusHidden || hidden.Phone != "" || hidden.Message == "" || phoneHits.Load() != before {
		t.Fatalf("hidden = %+v (phone route hit: %v)", hidden, phoneHits.Load() != before)
	}

	for _, id := range []int{3, 4, 5} {
		res, err := client.RevealListingPhone(ctx, id)
		if err != nil {
			t.Fatalf("listing %d: %v", id, err)
		}
		if res.Status != domain.PhoneStatusUnavailable || res.Phone != "" || res.Message == "" {
			t.Fatalf("listing %d = %+v", id, res)
		}
	}

	if _, err := client.RevealListingPhone(ctx, 6); err == nil {
		t.Fatal("want error for 500")
	} else {
		var apiErr *port.APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("want wrapped APIError, got %v", err)
		}
	}
	if _, err := client.RevealListingPhone(ctx, 404); err == nil {
		t.Fatal("want error for missing listing")
	}

	n := hits.Load()
	if _, err := client.RevealListingPhone(ctx, 0); err == nil || hits.Load() != n {
		t.Fatal("invalid id must fail before any HTTP call")
	}
}

func TestDecodePhoneNumber(t *testing.T) {
	cases := map[string]string{
		`"+387 61 000 000"`:                  "+387 61 000 000",
		`{"phone_number":"062000000"}`:       "062000000",
		`{"number":61000000}`:                "61000000",
		`{"data":"033/000-000"}`:             "033/000-000",
		`{"data":{"mobile":"(061) 000 00"}}`: "(061) 000 00",
		`{"phone":null}`:                     "",
		`{"phone":"12345"}`:                  "",
		`{"phone":"1234567890123456"}`:       "",
		`{"phone":"061\u0007000000"}`:        "061000000",
		`null`:                               "",
		``:                                   "",
		`[1,2]`:                              "",
	}
	for in, want := range cases {
		if got := decodePhoneNumber([]byte(in)); got != want {
			t.Errorf("decodePhoneNumber(%s) = %q, want %q", in, got, want)
		}
	}
}
