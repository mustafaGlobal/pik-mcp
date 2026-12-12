package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type trackMCPStub struct {
	port.PikGateway
	order    domain.DeliveryOrder
	asked    string
	orderHit int
}

func (g *trackMCPStub) ListOrders(context.Context, string, int) (domain.OrdersPage, error) {
	g.orderHit++
	return domain.OrdersPage{Orders: []domain.DeliveryOrder{g.order}, Page: 1, LastPage: 1}, nil
}

func (g *trackMCPStub) GetOrder(_ context.Context, id int) (domain.DeliveryOrder, error) {
	g.orderHit++
	if id != g.order.ID {
		return domain.DeliveryOrder{}, fmt.Errorf("order %d not found", id)
	}
	return g.order, nil
}

func (g *trackMCPStub) ConfirmOrder(context.Context, int) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

func (g *trackMCPStub) CancelOrder(context.Context, int, string) (domain.OrderMutationResult, error) {
	return domain.OrderMutationResult{}, nil
}

func (g *trackMCPStub) TrackShipment(_ context.Context, n string) (domain.ShipmentTracking, error) {
	g.asked = n
	return domain.ShipmentTracking{}, fmt.Errorf("%w (off)", port.ErrCarrierDisabled)
}

func TestMCPTrackShipment(t *testing.T) {
	gw := &trackMCPStub{order: domain.DeliveryOrder{ID: 901, TrackingNumber: "EE123456785BA", Status: domain.OrderStatus{Title: "U transportu"},
		StatusUpdates: []domain.OrderStatusUpdate{{Title: "U transportu", Timestamp: 1797000000}}}}
	ctx := context.Background()
	srv := NewServerWithOptions(gw, ServerOptions{})
	ct, st := mcpsdk.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *mcpsdk.Tool
	for _, tl := range tools.Tools {
		if tl.Name == "track_shipment" {
			tool = tl
		}
	}
	if tool == nil || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("track_shipment missing or not read-only: %+v", tool)
	}

	for _, args := range []map[string]any{{"order_id": 901}, {"tracking_number": "ee 123456785 ba"}} {
		res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "track_shipment", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%v: err=%v res=%+v", args, err, res)
		}
		var got domain.ShipmentTracking
		if err := json.Unmarshal([]byte(assertToolText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Source != "olx_order" || got.OrderID == nil || *got.OrderID != 901 || got.CurrentStatus != "U transportu" ||
			!strings.Contains(got.Warning, "PIK_BHPOSTA_TRACKING") || len(got.Events) != 1 || gw.asked != "EE123456785BA" {
			t.Fatalf("%v: got %+v asked=%q", args, got, gw.asked)
		}
	}

	gw.asked, gw.orderHit = "", 0
	for _, args := range []map[string]any{{}, {"order_id": -2}, {"order_id": 901, "tracking_number": "EE123456785BA"}, {"tracking_number": "EE123456786BA"}} {
		res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{Name: "track_shipment", Arguments: args})
		if err != nil || !res.IsError {
			t.Fatalf("%v should fail: err=%v res=%+v", args, err, res)
		}
	}
	if gw.asked != "" || gw.orderHit != 0 {
		t.Fatalf("invalid input reached the gateway: asked=%q orders=%d", gw.asked, gw.orderHit)
	}
}
