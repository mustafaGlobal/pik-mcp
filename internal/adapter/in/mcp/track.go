package mcp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

type trackShipmentArgs struct {
	OrderID        int    `json:"order_id,omitempty" jsonschema:"OLX.ba Delivery order ID (from list_orders)"`
	TrackingNumber string `json:"tracking_number,omitempty" jsonschema:"BH Post Express UPU S10 tracking number, e.g. EE123456785BA"`
}

func (a trackShipmentArgs) target() (string, error) {
	number := strings.TrimSpace(a.TrackingNumber)
	switch {
	case a.OrderID < 0:
		return "", fmt.Errorf("invalid order_id %d: must be positive", a.OrderID)
	case a.OrderID > 0 && number != "":
		return "", fmt.Errorf("pass either order_id or tracking_number, not both")
	case a.OrderID > 0:
		return strconv.Itoa(a.OrderID), nil
	case number != "":
		parsed, err := domain.ParseTrackingNumber(number)
		if err != nil {
			return "", err
		}
		return parsed, nil
	}
	return "", fmt.Errorf("order_id or tracking_number is required")
}

func registerTrackingReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "track_shipment",
		Title: "Track a BH Post Express / OLX Delivery shipment",
		Description: "Track a shipment by OLX.ba Delivery order_id or BH Post Express tracking_number (UPU S10, e.g. EE123456785BA). " +
			"Returns current_status, delivered (null when unknown), last_updated and events (UTC times), plus the order ID, status and items when an order is linked. " +
			"source says where the data came from: 'posta.ba' (carrier scans) or 'olx_order' (the OLX.ba order status history). " +
			"posta.ba scans are off unless the server runs with PIK_BHPOSTA_TRACKING=1, and posta.ba currently shows a reCAPTCHA check, so expect source 'olx_order' with a warning explaining why. " +
			"Requires login for order lookups; a bare tracking number scans at most 5 pages of the user's orders.",
		Annotations: readOnlyAnnotations("Track a BH Post Express / OLX Delivery shipment"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in trackShipmentArgs) (*mcpsdk.CallToolResult, domain.ShipmentTracking, error) {
		target, err := in.target()
		if err != nil {
			return nil, domain.ShipmentTracking{}, formatToolError(err)
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.ShipmentTracking, error) {
			return service.TrackShipment(c, gateway, target)
		})
	})
}
