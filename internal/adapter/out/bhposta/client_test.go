package bhposta

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// Fixtures are synthetic: no real posta.ba result page was ever captured
// (the page sits behind reCAPTCHA), so they model a plausible table.
const deliveredPage = `<html><head><script>var x = "<table><tr><td>fake</td></tr></table>";</script></head><body>
<table class="tracking">
<tr><th>Datum i vrijeme</th><th>Pošta</th><th>Opis događaja</th><th>Napomena</th></tr>
<tr><td>10.12.2026 09:15</td><td>71000 Sarajevo</td><td>Prijem pošiljke</td><td></td></tr>
<tr><td>12.12.2026 13:40:05</td><td>75000 Tuzla</td><td>Pošiljka uručena primaocu</td><td>&nbsp;Potpis&nbsp;</td></tr>
<tr><td>11.12.2026 07:02</td><td>Sortirni centar</td><td>U prevozu</td><td></td></tr>
</table></body></html>`

const transitPageNoHeader = `<table><tr><td>11.12.2026 07:02</td><td>Sortirni centar</td><td>Nije uručena, pokušaj dostave</td></tr></table>`

const recaptchaPage = `<html><body><a href="#content">Skip to content</a><div class="g-recaptcha" data-sitekey="x"></div><script src="https://www.google.com/recaptcha/api.js"></script></body></html>`

func TestTrackShipmentParsesEvents(t *testing.T) {
	var hits atomic.Int32
	var gotUA, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotUA = r.Header.Get("User-Agent")
		gotQuery = r.URL.RawQuery
		if r.URL.Path != "/pracenje-posiljaka/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(deliveredPage))
	}))
	defer srv.Close()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	c := &Client{Enabled: true, BaseURL: srv.URL, Now: func() time.Time { return now }}

	res, err := c.TrackShipment(context.Background(), "ee 123456785 ba")
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "prijemniBroj=EE123456785BA" || !strings.Contains(gotUA, "pik-mcp") {
		t.Fatalf("query=%q ua=%q", gotQuery, gotUA)
	}
	if res.TrackingNumber != "EE123456785BA" || res.Source != "posta.ba" || res.Carrier != "BH Post Express" {
		t.Fatalf("res = %+v", res)
	}
	if len(res.Events) != 3 {
		t.Fatalf("events = %+v", res.Events)
	}
	// Sorted oldest first; times converted from Sarajevo (UTC+1) to UTC.
	if *res.Events[0].Time != "2026-12-10T08:15:00Z" || *res.Events[2].Time != "2026-12-12T12:40:05Z" {
		t.Fatalf("times = %s, %s", *res.Events[0].Time, *res.Events[2].Time)
	}
	if res.CurrentStatus != "Pošiljka uručena primaocu" || res.Events[2].Location != "75000 Tuzla" || res.Events[2].Note != "Potpis" {
		t.Fatalf("latest = %+v", res.Events[2])
	}
	if res.LastUpdated == nil || *res.LastUpdated != "2026-12-12T12:40:05Z" || res.Delivered == nil || !*res.Delivered {
		t.Fatalf("last=%v delivered=%v", res.LastUpdated, res.Delivered)
	}

	// Cache hit within the TTL, a fresh request after it.
	res.Events[0].Status = "mutated"
	again, err := c.TrackShipment(context.Background(), "EE123456785BA")
	if err != nil || hits.Load() != 1 || again.Events[0].Status != "Prijem pošiljke" {
		t.Fatalf("cache: hits=%d err=%v first=%q", hits.Load(), err, again.Events[0].Status)
	}
	now = now.Add(DefaultTTL)
	if _, err := c.TrackShipment(context.Background(), "EE123456785BA"); err != nil || hits.Load() != 2 {
		t.Fatalf("after TTL: hits=%d err=%v", hits.Load(), err)
	}
}

func TestTrackShipmentPositionalAndUndelivered(t *testing.T) {
	res, err := parseTrackingPage([]byte(transitPageNoHeader), "EE123456785BA")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 || res.Events[0].Location != "Sortirni centar" || res.Delivered != nil {
		t.Fatalf("res = %+v", res)
	}
	// Unparsed time keeps the raw text and leaves last_updated unknown.
	res, err = parseTrackingPage([]byte(`<table><tr><td>jučer</td><td>Mostar</td><td>U prevozu</td></tr></table>`), "EE123456785BA")
	if err != nil || res.Events[0].Time != nil || res.Events[0].RawTime != "jučer" || res.LastUpdated != nil {
		t.Fatalf("res = %+v err=%v", res, err)
	}
}

func TestTrackShipmentFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"recaptcha gate", 200, recaptchaPage, port.ErrCarrierBlocked},
		{"forbidden", 403, "", port.ErrCarrierBlocked},
		{"rate limited", 429, "", port.ErrCarrierBlocked},
		{"not found text", 200, `<p>Nema podataka za traženi broj.</p>`, port.ErrShipmentNotFound},
		{"http 404", 404, "", port.ErrShipmentNotFound},
		{"markup changed", 200, `<div class="new-layout">Something else</div>`, port.ErrCarrierUnrecognized},
		{"substring is not a phrase", 200, `<p>Nema podatakaxyz</p>`, port.ErrCarrierUnrecognized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &Client{Enabled: true, BaseURL: srv.URL}
			_, err := c.TrackShipment(context.Background(), "EE123456785BA")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}

	t.Run("server error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
		defer srv.Close()
		_, err := (&Client{Enabled: true, BaseURL: srv.URL}).TrackShipment(context.Background(), "EE123456785BA")
		if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(200 * time.Millisecond)
		}))
		defer srv.Close()
		c := &Client{Enabled: true, BaseURL: srv.URL, HTTP: &http.Client{Timeout: 20 * time.Millisecond}}
		if _, err := c.TrackShipment(context.Background(), "EE123456785BA"); err == nil {
			t.Fatal("expected timeout error")
		}
	})
}

func TestTrackShipmentDisabledAndInvalid(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	t.Setenv(EnableEnv, "")
	c := NewFromEnv()
	c.BaseURL = srv.URL
	if _, err := c.TrackShipment(context.Background(), "EE123456785BA"); !errors.Is(err, port.ErrCarrierDisabled) {
		t.Fatalf("disabled err = %v", err)
	}
	t.Setenv(EnableEnv, "true")
	if !NewFromEnv().Enabled {
		t.Fatal("env true should enable")
	}
	enabled := &Client{Enabled: true, BaseURL: srv.URL}
	for _, bad := range []string{"", "EE123456786BA", "12345", "../../etc"} {
		if _, err := enabled.TrackShipment(context.Background(), bad); err == nil {
			t.Fatalf("%q should be rejected", bad)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid or disabled lookups made %d requests", hits.Load())
	}
}

func TestIsDeliveredStatus(t *testing.T) {
	for s, want := range map[string]bool{
		"Pošiljka uručena primaocu":   true,
		"Isporučeno":                  true,
		"Nije uručena":                false,
		"Neuručena, pokušaj dostave":  false,
		"U prevozu":                   false,
		"Uručenje u toku nije moguće": false,
	} {
		if got := isDeliveredStatus(s); got != want {
			t.Fatalf("isDeliveredStatus(%q) = %v, want %v", s, got, want)
		}
	}
}
