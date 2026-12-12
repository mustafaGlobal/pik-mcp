package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type shipmentStub struct {
	port.PikGateway
	orders      []domain.DeliveryOrder
	perPage     int
	listErr     error
	listCalls   int
	carrier     func(string) (domain.ShipmentTracking, error)
	carrierHits int
}

func (s *shipmentStub) ListOrders(_ context.Context, _ string, page int) (domain.OrdersPage, error) {
	s.listCalls++
	if s.listErr != nil {
		return domain.OrdersPage{}, s.listErr
	}
	per := s.perPage
	if per == 0 {
		per = 10
	}
	last := (len(s.orders) + per - 1) / per
	if last == 0 {
		last = 1
	}
	start := (page - 1) * per
	end := start + per
	if start > len(s.orders) {
		start = len(s.orders)
	}
	if end > len(s.orders) {
		end = len(s.orders)
	}
	return domain.OrdersPage{Orders: s.orders[start:end], Page: page, LastPage: last, PerPage: per, Total: len(s.orders)}, nil
}

func (s *shipmentStub) GetOrder(_ context.Context, id int) (domain.DeliveryOrder, error) {
	for _, o := range s.orders {
		if o.ID == id {
			return o, nil
		}
	}
	return domain.DeliveryOrder{}, fmt.Errorf("order %d not found", id)
}

func (s *shipmentStub) ConfirmOrder(context.Context, int) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

func (s *shipmentStub) CancelOrder(context.Context, int, string) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

type shipmentTrackerStub struct{ *shipmentStub }

func (s shipmentTrackerStub) TrackShipment(_ context.Context, n string) (domain.ShipmentTracking, error) {
	s.carrierHits++
	return s.carrier(n)
}

func sampleOrder() domain.DeliveryOrder {
	return domain.DeliveryOrder{
		ID: 901, TrackingNumber: "EE 123456785 BA", TrackingURL: "javascript:alert(1)",
		Status:  domain.OrderStatus{ID: 4, Title: "U transportu"},
		Carrier: &domain.OrderCarrier{Title: "BH Pošta"},
		StatusUpdates: []domain.OrderStatusUpdate{
			{Status: 4, Title: "U transportu", Timestamp: 1797000000},
			{Status: 1, Title: "Kreirana", Timestamp: 1796900000},
		},
		Listings:  []domain.OrderListing{{ID: 5, Title: "Test artikal"}},
		UpdatedAt: 1797000100,
	}
}

func carrierOK(n string) (domain.ShipmentTracking, error) {
	t := "2026-12-12T12:00:00Z"
	return domain.ShipmentTracking{TrackingNumber: n, Carrier: domain.CarrierBHPostExpress, Source: domain.ShipmentSourceCarrier, CurrentStatus: "U prevozu", LastUpdated: &t,
		Events: []domain.ShipmentEvent{{Time: &t, Status: "U prevozu"}}}, nil
}

func TestTrackShipmentByOrderID(t *testing.T) {
	ctx := context.Background()
	base := &shipmentStub{orders: []domain.DeliveryOrder{sampleOrder()}, carrier: carrierOK}
	gw := shipmentTrackerStub{base}
	res, err := TrackShipment(ctx, gw, "901")
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != "posta.ba" || res.OrderID == nil || *res.OrderID != 901 || res.OrderStatus != "U transportu" || len(res.Listings) != 1 {
		t.Fatalf("merged = %+v", res)
	}
	if res.TrackingURL != "" {
		t.Fatalf("non-http tracking url kept: %q", res.TrackingURL)
	}

	// Carrier blocked: fall back to the order status with a warning.
	base.carrier = func(string) (domain.ShipmentTracking, error) {
		return domain.ShipmentTracking{}, port.ErrCarrierBlocked
	}
	res, err = TrackShipment(ctx, gw, "901")
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != "olx_order" || res.CurrentStatus != "U transportu" || !strings.Contains(res.Warning, "reCAPTCHA") || res.Carrier != "BH Pošta" {
		t.Fatalf("fallback = %+v", res)
	}
	if len(res.Events) != 2 || res.Events[0].Status != "Kreirana" || *res.Events[1].Time != "2026-12-11T14:40:00Z" {
		t.Fatalf("events = %+v", res.Events)
	}
	if res.LastUpdated == nil || *res.LastUpdated != "2026-12-11T14:41:40Z" || res.Delivered != nil {
		t.Fatalf("last=%v delivered=%v", res.LastUpdated, res.Delivered)
	}

	// Gateway without a carrier tracker still answers from the order.
	res, err = TrackShipment(ctx, base, "901")
	if err != nil || res.Source != "olx_order" || !strings.Contains(res.Warning, "not available") {
		t.Fatalf("no tracker: %+v %v", res, err)
	}

	// Non-S10 number: carrier is not asked.
	o := sampleOrder()
	o.ID, o.TrackingNumber, o.DeliveredAt = 902, "A2B-77", 1797000500
	base.orders = append(base.orders, o)
	base.carrierHits = 0
	res, err = TrackShipment(ctx, gw, "902")
	if err != nil || res.Source != "olx_order" || !strings.Contains(res.Warning, "not a BH Post Express") || res.Delivered == nil || !*res.Delivered || base.carrierHits != 0 {
		t.Fatalf("non-S10: %+v %v", res, err)
	}

	if _, err := TrackShipment(ctx, gw, "999"); err == nil {
		t.Fatal("unknown order should fail")
	}
	for _, bad := range []string{"", "0", "-3", "hello", "EE123456786BA"} {
		if _, err := TrackShipment(ctx, gw, bad); err == nil {
			t.Fatalf("%q should fail", bad)
		}
	}
}

func TestTrackShipmentByNumber(t *testing.T) {
	ctx := context.Background()
	base := &shipmentStub{carrier: carrierOK}
	for i := 0; i < 23; i++ {
		base.orders = append(base.orders, domain.DeliveryOrder{ID: 100 + i, TrackingNumber: fmt.Sprintf("X%d", i), Status: domain.OrderStatus{Title: "Isporučena"}})
	}
	target := sampleOrder()
	base.orders = append(base.orders, target)
	gw := shipmentTrackerStub{base}

	// Carrier answers: no order scan.
	res, err := TrackShipment(ctx, gw, "ee123456785ba")
	if err != nil || res.Source != "posta.ba" || base.listCalls != 0 {
		t.Fatalf("carrier ok: %+v err=%v scans=%d", res, err, base.listCalls)
	}

	// Carrier disabled: the order is found on page 3.
	base.carrier = func(string) (domain.ShipmentTracking, error) {
		return domain.ShipmentTracking{}, fmt.Errorf("%w (set it)", port.ErrCarrierDisabled)
	}
	res, err = TrackShipment(ctx, gw, "EE123456785BA")
	if err != nil || res.Source != "olx_order" || res.OrderID == nil || *res.OrderID != 901 || !strings.Contains(res.Warning, "PIK_BHPOSTA_TRACKING") || base.listCalls != 3 {
		t.Fatalf("fallback: %+v err=%v scans=%d", res, err, base.listCalls)
	}

	// Carrier says the number does not exist: no scan, an error.
	base.listCalls = 0
	base.carrier = func(string) (domain.ShipmentTracking, error) {
		return domain.ShipmentTracking{}, port.ErrShipmentNotFound
	}
	if _, err := TrackShipment(ctx, gw, "EE123456785BA"); !errors.Is(err, port.ErrShipmentNotFound) || base.listCalls != 0 {
		t.Fatalf("not found: err=%v scans=%d", err, base.listCalls)
	}

	// Order beyond the scan bound: truncated message.
	base.carrier = func(string) (domain.ShipmentTracking, error) {
		return domain.ShipmentTracking{}, port.ErrCarrierBlocked
	}
	base.perPage = 4
	if _, err := TrackShipment(ctx, gw, "EE123456785BA"); err == nil || !strings.Contains(err.Error(), "first 5 pages") || base.listCalls != 5 {
		t.Fatalf("truncated: err=%v scans=%d", err, base.listCalls)
	}

	// Order list fails (e.g. not logged in): both reasons are reported.
	base.perPage, base.listErr = 10, errors.New("not logged in")
	if _, err := TrackShipment(ctx, gw, "EE123456785BA"); err == nil || !strings.Contains(err.Error(), "bot check") || !strings.Contains(err.Error(), "not logged in") {
		t.Fatalf("list error: %v", err)
	}

	// Number not among the orders.
	base.listErr = nil
	if _, err := TrackShipment(ctx, gw, "RR123456785BA"); err == nil || !strings.Contains(err.Error(), "no order with this tracking number") {
		t.Fatalf("missing: %v", err)
	}
}
