package port

import (
	"context"
	"errors"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// CarrierTracker is an optional outbound port that reads a shipment's scan
// history straight from the carrier (BH Post Express on posta.ba). It is
// separate from the PIK gateway: the composition root attaches it, and
// AsCarrierTracker detects it.
type CarrierTracker interface {
	// TrackShipment returns the carrier's events for a normalized UPU S10
	// tracking number.
	TrackShipment(ctx context.Context, trackingNumber string) (domain.ShipmentTracking, error)
}

// AsCarrierTracker returns gateway as CarrierTracker when supported.
func AsCarrierTracker(gateway PikGateway) (CarrierTracker, bool) {
	ct, ok := gateway.(CarrierTracker)
	return ct, ok
}

var (
	// ErrCarrierDisabled means carrier lookups are switched off (the default).
	ErrCarrierDisabled = errors.New("carrier tracking is disabled")
	// ErrCarrierBlocked means the carrier answered with a bot check (such as
	// reCAPTCHA) instead of tracking data. Callers must not try to get past it.
	ErrCarrierBlocked = errors.New("carrier tracking page is behind a bot check")
	// ErrShipmentNotFound means the carrier has no record of the number.
	ErrShipmentNotFound = errors.New("carrier has no record of this tracking number")
	// ErrCarrierUnrecognized means the carrier's page could not be parsed,
	// usually because its markup changed.
	ErrCarrierUnrecognized = errors.New("carrier tracking page was not recognised")
)
