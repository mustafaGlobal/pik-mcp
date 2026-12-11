package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseOrderFilters(t *testing.T) {
	cases := []struct {
		name  string
		parse func(string) (string, error)
		in    []string
		want  string
	}{
		{"state all", ParseOrderState, []string{"", "all", " ALL "}, ""},
		{"state active", ParseOrderState, []string{"active", "Aktivne"}, "active"},
		{"state finished", ParseOrderState, []string{"finished", "zavrsene", "završene"}, "finished"},
		{"courier all", ParseOrderCourier, []string{"", "all"}, ""},
		{"courier bhp", ParseOrderCourier, []string{"bhp", "BH-Post", "bh post express"}, "bhp"},
		{"courier a2b", ParseOrderCourier, []string{"a2b", "A2B"}, "a2b"},
		{"courier flex", ParseOrderCourier, []string{"flex", "moja-dostava", "Moja dostava"}, "flex"},
		{"payment all", ParseOrderPayment, []string{"", "all"}, ""},
		{"payment card", ParseOrderPayment, []string{"card", "kartica", "karticno", "Kartično"}, "card"},
		{"payment cod", ParseOrderPayment, []string{"cod", "pickup", "pouzece", "pouzećem", "Pri preuzimanju"}, "cod"},
	}
	for _, tc := range cases {
		for _, in := range tc.in {
			got, err := tc.parse(in)
			if err != nil || got != tc.want {
				t.Errorf("%s: parse(%q) = %q, %v; want %q", tc.name, in, got, err, tc.want)
			}
		}
	}
	for name, parse := range map[string]func(string) (string, error){
		"state": ParseOrderState, "courier": ParseOrderCourier, "payment": ParseOrderPayment,
	} {
		if _, err := parse("express"); err == nil || !strings.Contains(err.Error(), "must be") {
			t.Errorf("%s: expected error naming allowed values, got %v", name, err)
		}
	}
}

func TestOrderListQueryNormalize(t *testing.T) {
	q, err := OrderListQuery{Query: "  OLX37  "}.Normalize()
	if err != nil || q.Query != "OLX37" || q.Page != 1 {
		t.Fatalf("Normalize = %+v, %v", q, err)
	}
	if _, err := (OrderListQuery{Query: strings.Repeat("ž", 101)}).Normalize(); err == nil {
		t.Fatal("expected error for 101-rune query")
	}
	if _, err := (OrderListQuery{Query: strings.Repeat("ž", 100)}).Normalize(); err != nil {
		t.Fatalf("100 runes must pass: %v", err)
	}
	if _, err := (OrderListQuery{Role: "boss"}).Normalize(); err == nil {
		t.Fatal("expected invalid role error")
	}
	if (OrderListQuery{Role: "buying"}).HasFilters() {
		t.Fatal("role alone is not a client-side filter")
	}
	if !(OrderListQuery{Query: "x"}).HasFilters() {
		t.Fatal("query is a filter")
	}
}

func sampleFilterOrder() DeliveryOrder {
	return DeliveryOrder{
		ID: 3711066, CustomCode: "OLX3711066", TrackingNumber: "EE648027661BA",
		Status: OrderStatus{ID: 2}, Carrier: &OrderCarrier{Label: "bhp"}, PaymentMethod: "cod",
		Buyer: OrderParty{Username: "kupac1"}, Seller: OrderParty{Username: "vujs"},
		Listings: []OrderListing{{Title: "Laptop Lenovo i5"}},
	}
}

func TestOrderMatches(t *testing.T) {
	o := sampleFilterOrder()
	check := func(q OrderListQuery, want bool) {
		t.Helper()
		if got := OrderMatches(o, q); got != want {
			t.Errorf("OrderMatches(%+v) = %v, want %v", q, got, want)
		}
	}
	check(OrderListQuery{State: "active"}, true)
	check(OrderListQuery{State: "finished"}, false)
	check(OrderListQuery{Courier: "bhp"}, true)
	check(OrderListQuery{Courier: "a2b"}, false)
	check(OrderListQuery{Payment: "cod"}, true)
	check(OrderListQuery{Payment: "card"}, false)
	for _, q := range []string{"3711066", "olx3711", "ee6480", "LENOVO", "VUJS", "kupac"} {
		check(OrderListQuery{Query: q}, true)
	}
	check(OrderListQuery{Query: "samsung"}, false)
	check(OrderListQuery{State: "active", Courier: "bhp", Payment: "cod", Query: "lenovo"}, true)
	check(OrderListQuery{State: "active", Courier: "bhp", Payment: "card", Query: "lenovo"}, false)

	bare := o
	bare.Carrier = nil
	bare.PaymentMethod = ""
	if OrderMatches(bare, OrderListQuery{Courier: "bhp"}) || OrderMatches(bare, OrderListQuery{Payment: "cod"}) {
		t.Fatal("order without carrier/payment must not match courier/payment filters")
	}
}

func TestOrderStageAndFinished(t *testing.T) {
	want := map[int]string{0: "new", 1: "preparing", 2: "in_transit", 3: "in_transit", 4: "delivered", 5: "returned", 6: "cancelled", 9: "unknown"}
	for id, stage := range want {
		if got := OrderStage(id); got != stage {
			t.Errorf("OrderStage(%d) = %q, want %q", id, got, stage)
		}
		if got := OrderFinished(id); got != (id >= 4 && id <= 6) {
			t.Errorf("OrderFinished(%d) = %v", id, got)
		}
	}
}

func TestBuildOrderTracking(t *testing.T) {
	const t1, t2 = int64(1796148845), int64(1796148964)
	o := DeliveryOrder{
		ID: 3711066, CustomCode: "OLX3711066", Status: OrderStatus{ID: 2, Title: "Poslano"},
		StatusUpdates: []OrderStatusUpdate{
			{Status: 1, Title: "Odobreno", Timestamp: t2},
			{Status: 0, Title: "Čekanje", Timestamp: t1},
			{Status: 2, Title: "Poslano", Timestamp: 0},
		},
		TrackingURL:    "javascript:alert(1)",
		ExternalIDText: "Broj Najave BHP: 14285790",
		DeliveredAt:    t2,
	}
	tr := BuildOrderTracking(o)
	if tr.Stage != "in_transit" || tr.Finished || tr.Source != "pik_order" {
		t.Fatalf("unexpected stage/source: %+v", tr)
	}
	titles := []string{}
	for _, m := range tr.Milestones {
		titles = append(titles, m.Title)
	}
	if strings.Join(titles, ",") != "Čekanje,Odobreno,Poslano" {
		t.Fatalf("milestone order = %v", titles)
	}
	if tr.Milestones[0].At != "2026-12-01T18:14:05Z" || tr.Milestones[2].At != "" {
		t.Fatalf("milestone At = %q / %q", tr.Milestones[0].At, tr.Milestones[2].At)
	}
	for i, m := range tr.Milestones {
		if m.Current != (i == len(tr.Milestones)-1) {
			t.Fatalf("only the last milestone is current: %+v", tr.Milestones)
		}
	}
	if tr.TrackingURL != "" {
		t.Fatalf("unsafe tracking URL kept: %q", tr.TrackingURL)
	}
	if tr.Announcement != "Broj Najave BHP: 14285790" || tr.DeliveredAt == "" {
		t.Fatalf("announcement/delivered_at: %+v", tr)
	}

	o.TrackingURL = "https://www.posta.ba/pracenje-posiljaka/?prijemniBroj=EE648027661BA"
	o.StatusUpdates = nil
	o.DeliveredAt = 0
	tr = BuildOrderTracking(o)
	if tr.TrackingURL != o.TrackingURL || tr.DeliveredAt != "" {
		t.Fatalf("tracking URL/delivered_at: %+v", tr)
	}
	b, _ := json.Marshal(tr)
	if !strings.Contains(string(b), `"milestones":[]`) {
		t.Fatalf("empty milestones must encode as []: %s", b)
	}
}

func TestSafeHTTPURLTrims(t *testing.T) {
	if got := SafeHTTPURL("  https://x.ba/a\n"); got != "https://x.ba/a" {
		t.Fatalf("SafeHTTPURL did not trim: %q", got)
	}
}

func TestSafeHTTPURL(t *testing.T) {
	for _, keep := range []string{"https://x.ba/a", "http://x.ba", "HTTPS://x.ba/a"} {
		if SafeHTTPURL(keep) != keep {
			t.Errorf("SafeHTTPURL(%q) dropped a valid URL", keep)
		}
	}
	for _, drop := range []string{"javascript:alert(1)", "mailto:a@b", "/relative", "//x.ba", "ftp://x.ba", "", "https://", "https:\\\\evil.ba", "https:x.ba", " javascript:alert(1)"} {
		if got := SafeHTTPURL(drop); got != "" {
			t.Errorf("SafeHTTPURL(%q) = %q, want empty", drop, got)
		}
	}
}
