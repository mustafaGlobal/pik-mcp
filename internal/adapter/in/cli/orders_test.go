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

type ordersStubGateway struct {
	port.PikGateway
	lastRole    string
	lastQuery   domain.OrderListQuery
	listResult  *domain.OrdersPage
	confirmedID int
	cancelledID int
	cancelWhy   string
	order       domain.DeliveryOrder
}

func (g *ordersStubGateway) ListOrders(_ context.Context, query domain.OrderListQuery) (domain.OrdersPage, error) {
	q, err := query.Normalize()
	if err != nil {
		return domain.OrdersPage{}, err
	}
	g.lastQuery = query
	g.lastRole = q.Role
	if g.listResult != nil {
		return *g.listResult, nil
	}
	return domain.OrdersPage{
		Role:     q.Role,
		Page:     q.Page,
		LastPage: 1,
		Total:    1,
		Orders:   []domain.DeliveryOrder{g.order},
	}, nil
}

func (g *ordersStubGateway) GetOrder(_ context.Context, _ int) (domain.DeliveryOrder, error) {
	return g.order, nil
}

func (g *ordersStubGateway) TrackOrder(_ context.Context, _ int) (domain.OrderTracking, error) {
	return domain.BuildOrderTracking(g.order), nil
}

func (g *ordersStubGateway) ConfirmOrder(_ context.Context, orderID int) (domain.OrderMutationResult, error) {
	g.confirmedID = orderID
	return domain.OrderMutationResult{OrderID: orderID, Action: "confirm", Message: "Potvrđeno"}, nil
}

func (g *ordersStubGateway) CancelOrder(_ context.Context, orderID int, reason string) (domain.OrderMutationResult, error) {
	g.cancelledID = orderID
	g.cancelWhy = reason
	return domain.OrderMutationResult{OrderID: orderID, Action: "cancel", Message: "Otkazano"}, nil
}

var _ port.PikOrdersGateway = (*ordersStubGateway)(nil)

func TestCLIOrdersCommands(t *testing.T) {
	gw := &ordersStubGateway{
		order: domain.DeliveryOrder{
			ID:             3711066,
			CustomCode:     "OLX3711066",
			TrackingNumber: "BH123456",
			Status:         domain.OrderStatus{ID: 1, Title: "Odobreno"},
			Carrier:        &domain.OrderCarrier{ID: 2, Title: "BH Post Express"},
			Buyer:          domain.OrderParty{Username: "mustafa1234567", City: "Tuzla"},
			Seller:         domain.OrderParty{Username: "vujs", City: "Banja Luka"},
			Listings:       []domain.OrderListing{{ID: 79571154, Title: "Laptop Lenovo i5", URL: "https://olx.ba/artikal/79571154"}},
			Price:          450,
			DeliveryPrice:  11,
			TotalPrice:     461,
			StatusUpdates:  []domain.OrderStatusUpdate{{Status: 1, Title: "Odobreno", Timestamp: 1796148964}},
		},
	}

	// orders list --role buying --json
	var out bytes.Buffer
	code := Run(context.Background(), []string{"pik", "orders", "list", "--role", "buying", "--json"}, gw, &out)
	if code != 0 {
		t.Fatalf("orders list exit=%d out=%s", code, out.String())
	}
	var gotPage domain.OrdersPage
	if err := json.Unmarshal(out.Bytes(), &gotPage); err != nil {
		t.Fatalf("decode orders json: %v", err)
	}
	if len(gotPage.Orders) != 1 || gotPage.Orders[0].ID != 3711066 {
		t.Fatalf("unexpected orders list: %+v", gotPage)
	}

	// orders show 3711066 (human)
	out.Reset()
	code = Run(context.Background(), []string{"pik", "orders", "show", "3711066"}, gw, &out)
	if code != 0 || !strings.Contains(out.String(), "OLX3711066") || !strings.Contains(out.String(), "BH Post Express") {
		t.Fatalf("orders show failed: code=%d out=%s", code, out.String())
	}

	// accept & cancel require --yes
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "orders", "accept", "3711066"}, gw, &out); code == 0 {
		t.Fatal("expected orders accept without --yes to fail")
	}
	if code := Run(context.Background(), []string{"pik", "orders", "cancel", "3711066"}, gw, &out); code == 0 {
		t.Fatal("expected orders cancel without --yes to fail")
	}
	if gw.confirmedID != 0 || gw.cancelledID != 0 {
		t.Fatal("gateway must not be called without --yes")
	}

	// accept --yes --json
	out.Reset()
	code = Run(context.Background(), []string{"pik", "orders", "accept", "3711066", "--yes", "--json"}, gw, &out)
	if code != 0 || gw.confirmedID != 3711066 {
		t.Fatalf("orders accept --yes failed: code=%d confirmedID=%d out=%s", code, gw.confirmedID, out.String())
	}

	// cancel --yes --reason "Nema na stanju" --json
	out.Reset()
	code = Run(context.Background(), []string{"pik", "orders", "cancel", "3711066", "--yes", "--reason", "Nema na stanju", "--json"}, gw, &out)
	if code != 0 || gw.cancelledID != 3711066 || gw.cancelWhy != "Nema na stanju" {
		t.Fatalf("orders cancel --yes failed: code=%d id=%d reason=%q out=%s", code, gw.cancelledID, gw.cancelWhy, out.String())
	}
}

func TestCLIOrdersFiltersAndTrack(t *testing.T) {
	gw := &ordersStubGateway{
		order: domain.DeliveryOrder{
			ID:             3711066,
			CustomCode:     "OLX3711066",
			TrackingNumber: "EE648027661BA",
			TrackingURL:    "https://www.posta.ba/pracenje-posiljaka/?prijemniBroj=EE648027661BA",
			Status:         domain.OrderStatus{ID: 2, Title: "Poslano"},
			Carrier:        &domain.OrderCarrier{ID: 2, Label: "bhp", Title: "BH Post Express"},
			StatusUpdates: []domain.OrderStatusUpdate{
				{Status: 0, Title: "Čekanje", Timestamp: 1796148845},
				{Status: 2, Title: "Poslano", Description: "Paket preuzet", Timestamp: 1796148964},
			},
		},
	}
	ctx := context.Background()
	var out bytes.Buffer

	code := Run(ctx, []string{"pik", "orders", "list", "--state", "finished", "--courier", "bhp", "--payment", "cod", "-q", "lenovo"}, gw, &out)
	if code != 0 {
		t.Fatalf("filtered list exit=%d out=%s", code, out.String())
	}
	want := domain.OrderListQuery{Role: "all", State: "finished", Courier: "bhp", Payment: "cod", Query: "lenovo", Page: 1}
	if gw.lastQuery != want {
		t.Fatalf("query = %+v, want %+v", gw.lastQuery, want)
	}

	out.Reset()
	gw.lastQuery = domain.OrderListQuery{}
	if code := Run(ctx, []string{"pik", "orders", "list", "--courier", "dhl"}, gw, &out); code == 0 {
		t.Fatal("expected invalid courier to fail")
	}
	if gw.lastQuery != (domain.OrderListQuery{}) {
		t.Fatal("invalid courier must not reach a listing")
	}

	out.Reset()
	gw.listResult = &domain.OrdersPage{Orders: []domain.DeliveryOrder{}, Page: 1, LastPage: 1, Filters: &domain.OrderListQuery{State: "active"}, Scanned: 400, Truncated: true}
	if code := Run(ctx, []string{"pik", "orders", "list", "--state", "active"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(out.String(), "first 400 orders only") || !strings.Contains(out.String(), "No OLX Delivery orders match these filters.") {
		t.Fatalf("unexpected output: %s", out.String())
	}
	gw.listResult = nil

	out.Reset()
	gw.listResult = &domain.OrdersPage{Orders: []domain.DeliveryOrder{}, Page: 5, LastPage: 1, Total: 4, Filters: &domain.OrderListQuery{State: "finished"}}
	if code := Run(ctx, []string{"pik", "orders", "list", "--state", "finished", "--page", "5"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(out.String(), "Page 5 is past the last page (1) of 4 matching orders.") {
		t.Fatalf("unexpected past-end output: %s", out.String())
	}

	out.Reset()
	var errOut bytes.Buffer
	prevStderr := ordersStderr
	ordersStderr = &errOut
	gw.listResult = &domain.OrdersPage{Orders: []domain.DeliveryOrder{{ID: 1}}, Page: 1, LastPage: 1, Total: 1, Filters: &domain.OrderListQuery{State: "active"}, Scanned: 400, Truncated: true}
	code = Run(ctx, []string{"pik", "orders", "list", "--state", "active", "--jsonl"}, gw, &out)
	ordersStderr = prevStderr
	if code != 0 || !strings.Contains(errOut.String(), "first 400 orders only") || strings.Contains(out.String(), "first 400") {
		t.Fatalf("jsonl truncation note: exit=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	gw.listResult = nil

	out.Reset()
	if code := Run(ctx, []string{"pik", "orders", "track", "3711066"}, gw, &out); code != 0 {
		t.Fatalf("track exit=%d out=%s", code, out.String())
	}
	text := out.String()
	for _, s := range []string{"In transit", "BH Post Express", "EE648027661BA", "Courier link: https://www.posta.ba/", "> [", "Poslano — Paket preuzet"} {
		if !strings.Contains(text, s) {
			t.Fatalf("track output missing %q:\n%s", s, text)
		}
	}
	if strings.Index(text, "Čekanje") > strings.Index(text, "Poslano —") {
		t.Fatalf("milestones out of order:\n%s", text)
	}

	gw.order.TrackingNumber = ""
	gw.order.TrackingURL = ""
	gw.order.StatusUpdates = nil
	out.Reset()
	if code := Run(ctx, []string{"pik", "orders", "track", "3711066"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(out.String(), "Tracking:    not assigned yet") || strings.Contains(out.String(), "Courier link") {
		t.Fatalf("unexpected output: %s", out.String())
	}

	out.Reset()
	if code := Run(ctx, []string{"pik", "orders", "track", "3711066", "--json"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d", code)
	}
	var tr domain.OrderTracking
	if err := json.Unmarshal(out.Bytes(), &tr); err != nil || tr.OrderID != 3711066 || tr.Milestones == nil {
		t.Fatalf("track --json = %s (err %v)", out.String(), err)
	}
}
