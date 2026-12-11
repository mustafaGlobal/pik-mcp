package pik

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// orderFixture is one raw api.olx.ba delivery order with the given traits.
func orderFixture(id, status int, label string, payment any) map[string]any {
	o := map[string]any{
		"id":            id,
		"custom_code":   "OLX" + strconv.Itoa(id),
		"status":        map[string]any{"id": status, "title": "S" + strconv.Itoa(status)},
		"delivery_type": map[string]any{"id": 2, "label": label, "title": strings.ToUpper(label)},
		"buyer":         map[string]any{"username": "kupac"},
		"seller":        map[string]any{"username": "prodavac"},
		"listings":      []map[string]any{{"id": id, "title": "Listing " + strconv.Itoa(id)}},
		"status_updates": []map[string]any{
			{"status": 0, "title": "Čekanje", "timestamp": 1796148845},
			{"status": status, "title": "S" + strconv.Itoa(status), "timestamp": 1796148964},
		},
	}
	if payment != nil {
		o["payment"] = payment
	}
	return o
}

// ordersServer serves pages of 2 orders. lastPage is what meta claims.
func ordersServer(t *testing.T, pages [][]map[string]any, lastPage int, hits *atomic.Int32, status *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/delivery" || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		if st := int(status.Load()); st != 0 {
			w.WriteHeader(st)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"status": st, "message": "boom"}})
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		data := []map[string]any{}
		if page >= 1 && page <= len(pages) {
			data = pages[page-1]
		} else if page >= 1 && page <= lastPage {
			data = []map[string]any{orderFixture(9000000+page, 1, "a2b", nil)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data,
			"meta": map[string]any{"current_page": page, "last_page": lastPage, "per_page": 2, "total": 2 * lastPage},
		})
	}))
}

func sixOrders() [][]map[string]any {
	return [][]map[string]any{
		{orderFixture(1, 1, "bhp", map[string]any{"card": true}), orderFixture(2, 4, "bhp", map[string]any{"card": false})},
		{orderFixture(3711066, 2, "bhp", "pouzećem"), orderFixture(4, 6, "a2b", nil)},
		{orderFixture(5, 4, "flex", "card"), orderFixture(6, 5, "bhp", map[string]any{"card": false})},
	}
}

func newOrdersTestClient(t *testing.T, url string) *Client {
	t.Helper()
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-orders")
	return newSellerTestClient(url, t.TempDir(), true)
}

func TestListOrdersNoFiltersPassThrough(t *testing.T) {
	var hits atomic.Int32
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{orderFixture(1, 1, "bhp", nil)},
			"meta": map[string]any{"current_page": 2, "last_page": 3, "per_page": 20, "total": 41},
		})
	}))
	defer srv.Close()
	res, err := newOrdersTestClient(t, srv.URL).ListOrders(context.Background(), domain.OrderListQuery{Role: "selling", Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 || gotQuery != "page=2&role=selling" {
		t.Fatalf("hits=%d query=%q", hits.Load(), gotQuery)
	}
	if res.Page != 2 || res.LastPage != 3 || res.Total != 41 || res.Filters != nil || res.Role != "selling" {
		t.Fatalf("unexpected page: %+v", res)
	}
}

func TestListOrdersFiltersClientSide(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, sixOrders(), 3, &hits, &status)
	defer srv.Close()
	c := newOrdersTestClient(t, srv.URL)

	res, err := c.ListOrders(context.Background(), domain.OrderListQuery{State: "finished", Courier: "BHP"})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 page requests, got %d", hits.Load())
	}
	ids := []int{}
	for _, o := range res.Orders {
		ids = append(ids, o.ID)
	}
	if len(ids) != 2 || ids[0] != 2 || ids[1] != 6 {
		t.Fatalf("matches = %v", ids)
	}
	if res.Total != 2 || res.Page != 1 || res.LastPage != 1 || res.Scanned != 6 || res.Truncated {
		t.Fatalf("paging = %+v", res)
	}
	if res.Filters == nil || res.Filters.State != "finished" || res.Filters.Courier != "bhp" {
		t.Fatalf("filters echo = %+v", res.Filters)
	}

	pay, err := c.ListOrders(context.Background(), domain.OrderListQuery{Payment: "cod"})
	if err != nil {
		t.Fatal(err)
	}
	payIDs := []int{}
	for _, o := range pay.Orders {
		payIDs = append(payIDs, o.ID)
	}
	if len(payIDs) != 3 || payIDs[0] != 2 || payIDs[1] != 3711066 || payIDs[2] != 6 {
		t.Fatalf("cod matches = %v", payIDs)
	}

	empty, err := c.ListOrders(context.Background(), domain.OrderListQuery{State: "finished", Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(empty)
	if len(empty.Orders) != 0 || !strings.Contains(string(b), `"orders":[]`) {
		t.Fatalf("page past the matches must be empty []: %s", b)
	}
}

func TestListOrdersFilterScanCap(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, nil, 50, &hits, &status)
	defer srv.Close()
	res, err := newOrdersTestClient(t, srv.URL).ListOrders(context.Background(), domain.OrderListQuery{Courier: "a2b"})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != maxOrderLookupPages || !res.Truncated || res.Total != maxOrderLookupPages {
		t.Fatalf("hits=%d res=%+v", hits.Load(), res)
	}
}

func TestListOrdersInvalidFilter(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, sixOrders(), 3, &hits, &status)
	defer srv.Close()
	if _, err := newOrdersTestClient(t, srv.URL).ListOrders(context.Background(), domain.OrderListQuery{Courier: "dhl"}); err == nil {
		t.Fatal("expected invalid courier error")
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid filter must not hit the API, got %d requests", hits.Load())
	}
}

func TestDeliveryOrderPaymentAndTrackingURL(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`{"payment":{"card":true}}`, "card"},
		{`{"payment":{"card":false}}`, "cod"},
		{`{"payment":"Pouzećem"}`, "cod"},
		{`{"payment":{"type":"card"}}`, "card"},
		{`{"payment_type":"pickup"}`, ""},
		{`{"payment_type":"cash_on_delivery"}`, "cod"},
		{`{"payment_method":"Plaćanje pri preuzimanju"}`, "cod"},
		{`{"payment":"discard"}`, ""},
		{`{"payment":{"method":"pickup_point"}}`, ""},
		{`{"payment":"Kartično pri preuzimanju"}`, ""},
		{`{"card_payment":null}`, ""},
		{`{"is_card_payment":null}`, ""},
		{`{"card_payment":null,"is_card_payment":true}`, "card"},
		{`{"payment_method":"Kartično"}`, "card"},
		{`{"card_payment":true}`, "card"},
		{`{"is_card_payment":false}`, "cod"},
		{`{"payment":null}`, ""},
		{`{"payment":{"pending":true}}`, ""},
		{`{}`, ""},
	}
	for _, tc := range cases {
		var dto deliveryOrderDTO
		if err := json.Unmarshal([]byte(tc.raw), &dto); err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if got := dto.toDomain().PaymentMethod; got != tc.want {
			t.Errorf("%s: payment = %q, want %q", tc.raw, got, tc.want)
		}
	}
	var dto deliveryOrderDTO
	_ = json.Unmarshal([]byte(`{"tracking_url":"javascript:alert(1)"}`), &dto)
	if got := dto.toDomain().TrackingURL; got != "" {
		t.Fatalf("unsafe tracking_url kept: %q", got)
	}
}

func TestTrackOrder(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, sixOrders(), 3, &hits, &status)
	defer srv.Close()
	c := newOrdersTestClient(t, srv.URL)
	ctx := context.Background()

	tr, err := c.TrackOrder(ctx, 3711066)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Stage != "in_transit" || tr.Carrier == nil || tr.Carrier.Label != "bhp" || len(tr.Milestones) != 2 || !tr.Milestones[1].Current {
		t.Fatalf("unexpected tracking: %+v", tr)
	}
	if _, err := c.TrackOrder(ctx, 777); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := c.TrackOrder(ctx, 0); err == nil || !strings.Contains(err.Error(), "positive") {
		t.Fatalf("expected positive-ID error, got %v", err)
	}
	for _, st := range []int{http.StatusUnprocessableEntity, http.StatusInternalServerError} {
		status.Store(int32(st))
		_, err := c.TrackOrder(ctx, 3711066)
		var apiErr *port.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != st || errors.Is(err, port.ErrNotFound) {
			t.Fatalf("status %d: expected the API error passed through, got %v", st, err)
		}
	}
}

func TestGetOrderNotFoundOnTruncatedScan(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, nil, 50, &hits, &status)
	defer srv.Close()
	_, err := newOrdersTestClient(t, srv.URL).GetOrder(context.Background(), 3711066)
	if !errors.Is(err, port.ErrNotFound) || !strings.Contains(err.Error(), "not found in the first 20 orders") || !strings.Contains(err.Error(), "lookup limit") {
		t.Fatalf("expected scoped not-found, got %v", err)
	}
}

func TestListOrdersHugePageRejected(t *testing.T) {
	var hits, status atomic.Int32
	srv := ordersServer(t, sixOrders(), 3, &hits, &status)
	defer srv.Close()
	c := newOrdersTestClient(t, srv.URL)
	for _, q := range []domain.OrderListQuery{
		{State: "active", Page: 1729382256910270464},
		{Page: domain.MaxOrderListPage + 1},
	} {
		if _, err := c.ListOrders(context.Background(), q); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("%+v: expected page limit error, got %v", q, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("rejected page must not hit the API, got %d requests", hits.Load())
	}
	res, err := c.ListOrders(context.Background(), domain.OrderListQuery{State: "active", Page: domain.MaxOrderListPage})
	if err != nil || len(res.Orders) != 0 || res.Total != 2 || res.LastPage != 1 {
		t.Fatalf("page past the end: res=%+v err=%v", res, err)
	}
}

func TestListOrdersFilterStopsOnceEnough(t *testing.T) {
	var dHits atomic.Int32
	dense := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dHits.Add(1)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		data := make([]map[string]any, 0, 20)
		for i := 0; i < 20; i++ {
			data = append(data, orderFixture(page*100+i, 1, "bhp", nil))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data,
			"meta": map[string]any{"current_page": page, "last_page": 10, "per_page": 20, "total": 200},
		})
	}))
	defer dense.Close()
	res, err := newOrdersTestClient(t, dense.URL).ListOrders(context.Background(), domain.OrderListQuery{State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if dHits.Load() != 2 || !res.Truncated || len(res.Orders) != 20 || res.Total != 40 || res.LastPage != 2 {
		t.Fatalf("early stop: hits=%d total=%d last=%d n=%d truncated=%v", dHits.Load(), res.Total, res.LastPage, len(res.Orders), res.Truncated)
	}
}

func TestListOrdersCourierByTitle(t *testing.T) {
	var hits, status atomic.Int32
	o := orderFixture(7, 1, "", nil)
	o["delivery_type"] = map[string]any{"id": 3, "title": "Moja dostava"}
	srv := ordersServer(t, [][]map[string]any{{o, orderFixture(8, 1, "bhp", nil)}}, 1, &hits, &status)
	defer srv.Close()
	res, err := newOrdersTestClient(t, srv.URL).ListOrders(context.Background(), domain.OrderListQuery{Courier: "flex"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Orders) != 1 || res.Orders[0].ID != 7 {
		t.Fatalf("courier by title: %+v", res.Orders)
	}
}
