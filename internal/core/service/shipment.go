package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// MaxShipmentOrderScanPages bounds the order scan used to find the OLX.ba
// order behind a bare tracking number.
const MaxShipmentOrderScanPages = 5

// TrackShipment tracks a shipment given an OLX.ba order ID or a UPU S10
// tracking number.
//
// For an order ID it loads the order and, when the order has an S10 tracking
// number, asks the carrier for scans, merging the order's metadata into the
// result. For a tracking number it asks the carrier first and only scans the
// user's orders (at most MaxShipmentOrderScanPages pages) when the carrier
// cannot answer. When the carrier cannot answer, the result falls back to the
// OLX.ba order status (source "olx_order") with a warning saying why.
func TrackShipment(ctx context.Context, gateway port.PikGateway, input string) (domain.ShipmentTracking, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return domain.ShipmentTracking{}, fmt.Errorf("an order ID or tracking number is required")
	}
	tracker, hasTracker := port.AsCarrierTracker(gateway)

	if id, err := strconv.Atoi(input); err == nil {
		if id <= 0 {
			return domain.ShipmentTracking{}, fmt.Errorf("invalid order id %d: must be positive", id)
		}
		og, ok := port.AsOrdersGateway(gateway)
		if !ok {
			return domain.ShipmentTracking{}, fmt.Errorf("gateway does not support orders")
		}
		order, err := og.GetOrder(ctx, id)
		if err != nil {
			return domain.ShipmentTracking{}, fmt.Errorf("loading order %d: %w", id, err)
		}
		number := strings.ToUpper(strings.Join(strings.Fields(order.TrackingNumber), ""))
		if number == "" {
			return orderTracking(order, "", "the order has no tracking number yet; showing the OLX.ba order status"), nil
		}
		if !domain.IsS10TrackingNumber(number) {
			return orderTracking(order, number, "the tracking number is not a BH Post Express (UPU S10) number, so posta.ba was not asked; showing the OLX.ba order status"), nil
		}
		if !hasTracker {
			return orderTracking(order, number, "carrier tracking is not available in this build; showing the OLX.ba order status"), nil
		}
		res, cerr := tracker.TrackShipment(ctx, number)
		if cerr != nil {
			return orderTracking(order, number, carrierFallbackWarning(cerr)), nil
		}
		mergeOrder(&res, order)
		return res, nil
	}

	number, err := domain.ParseTrackingNumber(input)
	if err != nil {
		return domain.ShipmentTracking{}, fmt.Errorf("%q is neither an order ID nor a tracking number: %w", input, err)
	}
	var cerr error = port.ErrCarrierDisabled
	if hasTracker {
		res, err := tracker.TrackShipment(ctx, number)
		if err == nil {
			return res, nil
		}
		cerr = err
	}
	if errors.Is(cerr, port.ErrShipmentNotFound) {
		return domain.ShipmentTracking{}, fmt.Errorf("tracking %s: %w", number, cerr)
	}
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return domain.ShipmentTracking{}, fmt.Errorf("tracking %s: %w", number, cerr)
	}
	order, found, truncated, serr := findOrderByTracking(ctx, og, number)
	if serr != nil {
		return domain.ShipmentTracking{}, fmt.Errorf("tracking %s: %v; looking for an OLX.ba order with this number also failed: %w", number, cerr, serr)
	}
	if !found {
		scope := "in your OLX.ba orders"
		if truncated {
			scope = fmt.Sprintf("in the first %d pages of your OLX.ba orders; pass the order ID instead", MaxShipmentOrderScanPages)
		}
		return domain.ShipmentTracking{}, fmt.Errorf("tracking %s: %v; no order with this tracking number was found %s", number, cerr, scope)
	}
	return orderTracking(order, number, carrierFallbackWarning(cerr)), nil
}

func carrierFallbackWarning(err error) string {
	switch {
	case errors.Is(err, port.ErrCarrierDisabled):
		return "posta.ba scans are off (set PIK_BHPOSTA_TRACKING=1 to try them); showing the OLX.ba order status"
	case errors.Is(err, port.ErrCarrierBlocked):
		return "posta.ba answered with a bot check (reCAPTCHA), so its scans could not be read; showing the OLX.ba order status"
	case errors.Is(err, port.ErrShipmentNotFound):
		return "posta.ba has no scans for this number yet; showing the OLX.ba order status"
	case errors.Is(err, port.ErrCarrierUnrecognized):
		return "the posta.ba page was not recognised; showing the OLX.ba order status"
	default:
		return fmt.Sprintf("posta.ba could not be reached (%v); showing the OLX.ba order status", err)
	}
}

func findOrderByTracking(ctx context.Context, og port.PikOrdersGateway, number string) (domain.DeliveryOrder, bool, bool, error) {
	for page := 1; page <= MaxShipmentOrderScanPages; page++ {
		res, err := og.ListOrders(ctx, "", page)
		if err != nil {
			return domain.DeliveryOrder{}, false, false, err
		}
		for _, o := range res.Orders {
			if strings.EqualFold(strings.Join(strings.Fields(o.TrackingNumber), ""), number) {
				return o, true, false, nil
			}
		}
		if res.LastPage <= page || len(res.Orders) == 0 {
			return domain.DeliveryOrder{}, false, false, nil
		}
	}
	return domain.DeliveryOrder{}, false, true, nil
}

// orderTracking builds a tracking result from the OLX.ba order alone.
func orderTracking(order domain.DeliveryOrder, number, warning string) domain.ShipmentTracking {
	res := domain.ShipmentTracking{
		TrackingNumber: number,
		Source:         domain.ShipmentSourceOrder,
		CurrentStatus:  strings.TrimSpace(order.Status.Title),
		Events:         []domain.ShipmentEvent{},
		Warning:        warning,
	}
	if order.Carrier != nil {
		res.Carrier = strings.TrimSpace(order.Carrier.Title)
	}
	if res.Carrier == "" && domain.IsS10TrackingNumber(number) {
		res.Carrier = domain.CarrierBHPostExpress
	}
	updates := append([]domain.OrderStatusUpdate{}, order.StatusUpdates...)
	sort.SliceStable(updates, func(i, j int) bool { return updates[i].Timestamp < updates[j].Timestamp })
	var latest int64
	for _, u := range updates {
		e := domain.ShipmentEvent{Status: strings.TrimSpace(u.Title), Note: strings.TrimSpace(u.Description)}
		if e.Status == "" {
			continue
		}
		if u.Timestamp > 0 {
			t := time.Unix(u.Timestamp, 0).UTC().Format(time.RFC3339)
			e.Time = &t
			if u.Timestamp > latest {
				latest = u.Timestamp
			}
		}
		res.Events = append(res.Events, e)
	}
	if order.UpdatedAt > latest {
		latest = order.UpdatedAt
	}
	if latest > 0 {
		t := time.Unix(latest, 0).UTC().Format(time.RFC3339)
		res.LastUpdated = &t
	}
	if order.DeliveredAt > 0 {
		yes := true
		res.Delivered = &yes
	}
	mergeOrder(&res, order)
	return res
}

func mergeOrder(res *domain.ShipmentTracking, order domain.DeliveryOrder) {
	id := order.ID
	res.OrderID = &id
	res.OrderStatus = strings.TrimSpace(order.Status.Title)
	if u := strings.TrimSpace(order.TrackingURL); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		res.TrackingURL = u
	}
	if len(order.Listings) > 0 {
		res.Listings = append([]domain.OrderListing{}, order.Listings...)
	}
}
