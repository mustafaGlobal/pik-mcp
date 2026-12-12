package domain

import (
	"fmt"
	"strings"
)

// Carrier shipment tracking (BH Post Express / posta.ba).

const (
	// CarrierBHPostExpress names JP BH Pošta's express service, which carries
	// OLX Delivery (Brza dostava) parcels with UPU S10 numbers.
	CarrierBHPostExpress = "BH Post Express"

	// ShipmentSourceCarrier marks tracking read from the carrier (posta.ba).
	ShipmentSourceCarrier = "posta.ba"
	// ShipmentSourceOrder marks tracking built from the OLX.ba order status.
	ShipmentSourceOrder = "olx_order"
)

// ShipmentEvent is one scan or status change of a shipment.
type ShipmentEvent struct {
	// Time is the event time as UTC RFC3339, or null when it could not be
	// parsed; RawTime then keeps the text as shown.
	Time     *string `json:"time"`
	RawTime  string  `json:"raw_time,omitempty"`
	Location string  `json:"location,omitempty"`
	Status   string  `json:"status"`
	Note     string  `json:"note,omitempty"`
}

// ShipmentTracking is a normalized tracking result.
type ShipmentTracking struct {
	TrackingNumber string `json:"tracking_number,omitempty"`
	Carrier        string `json:"carrier,omitempty"`
	// Source says where the events came from: "posta.ba" or "olx_order".
	Source        string  `json:"source"`
	CurrentStatus string  `json:"current_status"`
	LastUpdated   *string `json:"last_updated"`
	// Delivered is true when the source reports delivery, null when unknown.
	Delivered *bool           `json:"delivered"`
	Events    []ShipmentEvent `json:"events"`

	OrderID     *int           `json:"order_id,omitempty"`
	OrderStatus string         `json:"order_status,omitempty"`
	TrackingURL string         `json:"tracking_url,omitempty"`
	Listings    []OrderListing `json:"listings,omitempty"`

	Warning string `json:"warning,omitempty"`
}

// s10Weights are the UPU S10 check-digit weights for the 8 serial digits.
var s10Weights = [8]int{8, 6, 4, 2, 3, 5, 9, 7}

// ParseTrackingNumber normalizes a UPU S10 tracking number (two letters, eight
// serial digits, a check digit, a two-letter country code, e.g.
// "EE123456785BA"). Spaces and dashes are removed and letters upper-cased. The
// check digit must match.
func ParseTrackingNumber(raw string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if r == ' ' || r == '-' {
			continue
		}
		b.WriteRune(r)
	}
	s := b.String()
	if s == "" {
		return "", fmt.Errorf("tracking number is required")
	}
	if !IsS10TrackingNumber(s) {
		return "", fmt.Errorf("invalid tracking number %q: expected the UPU S10 format, two letters, nine digits and two letters (e.g. EE123456785BA)", raw)
	}
	return s, nil
}

// IsS10TrackingNumber reports whether s is an upper-case UPU S10 number with a
// valid check digit.
func IsS10TrackingNumber(s string) bool {
	if len(s) != 13 {
		return false
	}
	for i := 0; i < 13; i++ {
		c := s[i]
		switch {
		case i < 2 || i > 10:
			if c < 'A' || c > 'Z' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	sum := 0
	for i, w := range s10Weights {
		sum += int(s[2+i]-'0') * w
	}
	check := 11 - sum%11
	switch check {
	case 10:
		check = 0
	case 11:
		check = 5
	}
	return int(s[10]-'0') == check
}
