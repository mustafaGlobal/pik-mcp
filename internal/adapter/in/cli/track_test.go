package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type trackCLIStub struct {
	port.PikGateway
	order      domain.DeliveryOrder
	carrierErr error
	asked      string
}

func (g *trackCLIStub) ListOrders(context.Context, string, int) (domain.OrdersPage, error) {
	return domain.OrdersPage{Orders: []domain.DeliveryOrder{g.order}, Page: 1, LastPage: 1}, nil
}

func (g *trackCLIStub) GetOrder(_ context.Context, id int) (domain.DeliveryOrder, error) {
	if id != g.order.ID {
		return domain.DeliveryOrder{}, fmt.Errorf("order %d not found", id)
	}
	return g.order, nil
}

func (g *trackCLIStub) ConfirmOrder(context.Context, int) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

func (g *trackCLIStub) CancelOrder(context.Context, int, string) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

func (g *trackCLIStub) TrackShipment(_ context.Context, n string) (domain.ShipmentTracking, error) {
	g.asked = n
	if g.carrierErr != nil {
		return domain.ShipmentTracking{}, g.carrierErr
	}
	t := "2026-12-12T12:40:05Z"
	yes := true
	return domain.ShipmentTracking{TrackingNumber: n, Carrier: domain.CarrierBHPostExpress, Source: domain.ShipmentSourceCarrier,
		CurrentStatus: "Pošiljka uručena", LastUpdated: &t, Delivered: &yes,
		Events: []domain.ShipmentEvent{{Time: &t, Location: "75000 Tuzla", Status: "Pošiljka uručena"}}}, nil
}

var (
	_ port.PikOrdersGateway = (*trackCLIStub)(nil)
	_ port.CarrierTracker   = (*trackCLIStub)(nil)
)

func TestCLITrack(t *testing.T) {
	gw := &trackCLIStub{order: domain.DeliveryOrder{ID: 901, TrackingNumber: "EE123456785BA", Status: domain.OrderStatus{Title: "U transportu"},
		Listings: []domain.OrderListing{{ID: 5, Title: "Test artikal"}}}}

	var out bytes.Buffer
	if code := Run(context.Background(), []string{"pik", "track", "901"}, gw, &out); code != 0 {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
	for _, want := range []string{"Shipment EE123456785BA (BH Post Express), order 901", "Pošiljka uručena (delivered)", "[source: posta.ba]", "Test artikal", "75000 Tuzla"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}

	gw.carrierErr = port.ErrCarrierBlocked
	out.Reset()
	if code := Run(context.Background(), []string{"pik", "shipment", "ee123456785ba", "--json"}, gw, &out); code != 0 {
		t.Fatalf("json exit=%d out=%s", code, out.String())
	}
	var res domain.ShipmentTracking
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if gw.asked != "EE123456785BA" || res.Source != "olx_order" || res.CurrentStatus != "U transportu" || !strings.Contains(res.Warning, "reCAPTCHA") {
		t.Fatalf("fallback = %+v asked=%q", res, gw.asked)
	}

	gw.asked = ""
	for _, bad := range []string{"EE123456786BA", "abc"} {
		out.Reset()
		if code := Run(context.Background(), []string{"pik", "track", bad}, gw, &out); code == 0 {
			t.Fatalf("%q should fail", bad)
		}
	}
	if gw.asked != "" {
		t.Fatalf("invalid input reached the carrier: %q", gw.asked)
	}
}
