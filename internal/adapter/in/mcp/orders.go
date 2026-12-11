package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type listOrdersArgs struct {
	Role    string `json:"role,omitempty" jsonschema:"filter by role: 'all' (default), 'buying' (outgoing), or 'selling' (incoming)"`
	State   string `json:"state,omitempty" jsonschema:"filter by state: 'all' (default), 'active', or 'finished' (delivered, returned or cancelled)"`
	Courier string `json:"courier,omitempty" jsonschema:"filter by courier: 'all' (default), 'bhp' (BH Post Express), 'a2b', or 'flex' (Moja dostava)"`
	Payment string `json:"payment,omitempty" jsonschema:"filter by payment method: 'all' (default), 'card', or 'cod' (cash on delivery)"`
	Query   string `json:"query,omitempty" jsonschema:"search order ID, custom code, tracking number, listing titles, buyer and seller (max 100 characters)"`
	Page    int    `json:"page,omitempty" jsonschema:"result page, 1-based (default 1)"`
}

type trackOrderArgs struct {
	OrderID int `json:"order_id" jsonschema:"OLX Delivery order ID"`
}

type getOrderArgs struct {
	OrderID int `json:"order_id" jsonschema:"OLX Delivery order ID"`
}

type acceptOrderArgs struct {
	OrderID int  `json:"order_id" jsonschema:"incoming OLX Delivery order ID to accept/confirm"`
	Confirm bool `json:"confirm,omitempty" jsonschema:"must be true to confirm accepting this delivery order"`
}

type cancelOrderArgs struct {
	OrderID int    `json:"order_id" jsonschema:"OLX Delivery order ID to cancel"`
	Reason  string `json:"reason,omitempty" jsonschema:"optional cancellation reason"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to confirm cancelling this delivery order"`
}

func registerOrdersReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_orders",
		Title:       "List OLX Delivery (Brza dostava) orders",
		Description: "List authenticated OLX Delivery (Brza dostava) orders with status, carrier, tracking info, and prices. Filters: role ('all', 'buying', 'selling'), state ('active', 'finished'), courier ('bhp', 'a2b', 'flex'), payment ('card', 'cod'), and a search query. State/courier/payment/query are applied client-side: each filtered call reads API pages one by one (up to 20, stopping once the requested page is filled), so it is slower than an unfiltered call. 'truncated' is true when the scan stopped before the last API page; 'total' and 'last_page' are then lower bounds. 'filters' echoes what was applied.",
		Annotations: readOnlyAnnotations("List OLX Delivery orders"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listOrdersArgs) (*mcpsdk.CallToolResult, domain.OrdersPage, error) {
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return nil, domain.OrdersPage{}, fmt.Errorf("gateway does not support delivery orders")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.OrdersPage, error) {
			return og.ListOrders(c, domain.OrderListQuery{
				Role: in.Role, State: in.State, Courier: in.Courier, Payment: in.Payment, Query: in.Query, Page: in.Page,
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_order",
		Title:       "Get OLX Delivery order detail and tracking",
		Description: "Fetch full details, buyer/seller info, carrier, tracking number, and status timeline for a single OLX Delivery order by order_id. Looks the order up in the first 20 pages of your orders; older orders are reported as not found.",
		Annotations: readOnlyAnnotations("Get OLX Delivery order detail"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in getOrderArgs) (*mcpsdk.CallToolResult, domain.DeliveryOrder, error) {
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return nil, domain.DeliveryOrder{}, fmt.Errorf("gateway does not support delivery orders")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.DeliveryOrder, error) {
			return og.GetOrder(c, in.OrderID)
		})
	})

	registerOrderTrackingTool(server, gateway)
}

func registerOrderTrackingTool(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "track_order",
		Title:       "Track an OLX Delivery order shipment",
		Description: "Follow an OLX Delivery (Brza dostava) order's shipment (Prati pošiljku): stage (new, preparing, in_transit, delivered, returned, cancelled), finished flag, courier, tracking number, announcement, courier tracking link (http/https only), and ordered status milestones with the current one marked. Built from PIK's own order data; detailed courier scan events are not included. Looks the order up in the first 20 pages of your orders; older orders are reported as not found.",
		Annotations: readOnlyAnnotations("Track an OLX Delivery order"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in trackOrderArgs) (*mcpsdk.CallToolResult, domain.OrderTracking, error) {
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return nil, domain.OrderTracking{}, fmt.Errorf("gateway does not support delivery orders")
		}
		if in.OrderID <= 0 {
			return nil, domain.OrderTracking{}, fmt.Errorf("order_id must be positive")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.OrderTracking, error) {
			return og.TrackOrder(c, in.OrderID)
		})
	})
}

func registerOrdersWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "accept_order",
		Title:       "Accept/confirm an incoming OLX Delivery order",
		Description: "Confirm an incoming OLX Delivery (Brza dostava) order as the seller. Requires --enable-writes, OAuth write scope, and confirm=true.",
		Annotations: writeOnceAnnotations("Accept/confirm an incoming OLX Delivery order"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in acceptOrderArgs) (*mcpsdk.CallToolResult, domain.OrderMutationResult, error) {
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return nil, domain.OrderMutationResult{}, fmt.Errorf("gateway does not support delivery orders")
		}
		return runWriteTool(ctx, gateway, req, "accept_order", in.OrderID, func(meta *writeAuditMeta) error {
			if in.OrderID <= 0 {
				return fmt.Errorf("order_id must be positive")
			}
			if !in.Confirm {
				meta.outcome = "denied_confirm"
				return fmt.Errorf("accept_order requires confirm=true to confirm accepting order #%d", in.OrderID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.OrderMutationResult, error) {
			return og.ConfirmOrder(c, in.OrderID)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "cancel_order",
		Title:       "Cancel an OLX Delivery order",
		Description: "Cancel an OLX Delivery (Brza dostava) order. Requires --enable-writes, OAuth write scope, and confirm=true.",
		Annotations: destructiveAnnotations("Cancel an OLX Delivery order"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in cancelOrderArgs) (*mcpsdk.CallToolResult, domain.OrderMutationResult, error) {
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return nil, domain.OrderMutationResult{}, fmt.Errorf("gateway does not support delivery orders")
		}
		return runWriteTool(ctx, gateway, req, "cancel_order", in.OrderID, func(meta *writeAuditMeta) error {
			if in.OrderID <= 0 {
				return fmt.Errorf("order_id must be positive")
			}
			if !in.Confirm {
				meta.outcome = "denied_confirm"
				return fmt.Errorf("cancel_order requires confirm=true to confirm cancelling order #%d", in.OrderID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.OrderMutationResult, error) {
			return og.CancelOrder(c, in.OrderID, in.Reason)
		})
	})
}
