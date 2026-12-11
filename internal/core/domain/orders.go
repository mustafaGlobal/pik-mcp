package domain

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// OrderStatus represents the current state of an OLX Delivery (Brza dostava) order.
type OrderStatus struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// OrderStatusUpdate represents one timestamped status transition in order tracking history.
type OrderStatusUpdate struct {
	Status      int    `json:"status"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Timestamp   int64  `json:"timestamp,omitempty"`
}

// OrderCarrier describes the courier service handling an OLX Delivery shipment.
type OrderCarrier struct {
	ID          int    `json:"id"`
	Label       string `json:"label,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// OrderParty identifies either the buyer or the seller on a delivery order.
type OrderParty struct {
	ID       int    `json:"id,omitempty"`
	Username string `json:"username"`
	Name     string `json:"name,omitempty"`
	City     string `json:"city,omitempty"`
	Avatar   string `json:"avatar,omitempty"`
}

// OrderListing summarizes a listing included in a delivery order.
type OrderListing struct {
	ID           int      `json:"id"`
	Title        string   `json:"title"`
	Slug         string   `json:"slug,omitempty"`
	DisplayPrice string   `json:"display_price,omitempty"`
	Price        *float64 `json:"price,omitempty"`
	URL          string   `json:"url,omitempty"`
}

// DeliveryOrder represents one OLX Delivery (Brza dostava) order and its tracking info.
type DeliveryOrder struct {
	ID               int                 `json:"id"`
	CustomCode       string              `json:"custom_code,omitempty"`
	TrackingNumber   string              `json:"tracking_number,omitempty"`
	TrackingURL      string              `json:"tracking_url,omitempty"`
	ExternalID       int64               `json:"external_id,omitempty"`
	ExternalIDText   string              `json:"external_id_text,omitempty"`
	Status           OrderStatus         `json:"status"`
	StatusUpdates    []OrderStatusUpdate `json:"status_updates,omitempty"`
	Carrier          *OrderCarrier       `json:"carrier,omitempty"`
	Buyer            OrderParty          `json:"buyer"`
	Seller           OrderParty          `json:"seller"`
	Listings         []OrderListing      `json:"listings,omitempty"`
	Price            float64             `json:"price"`
	DeliveryPrice    float64             `json:"delivery_price"`
	TotalPrice       float64             `json:"total_price"`
	PaymentMethod    string              `json:"payment_method,omitempty"`
	SellerPaysFee    bool                `json:"seller_pays_fee,omitempty"`
	Note             string              `json:"note,omitempty"`
	CanCancel        bool                `json:"can_cancel"`
	CanGenerateSlip  bool                `json:"can_generate_slip"`
	CanLeaveFeedback bool                `json:"can_leave_feedback"`
	HasFeedback      bool                `json:"has_feedback"`
	IsDelayed        bool                `json:"is_delayed,omitempty"`
	IsDeliveryLate   bool                `json:"is_delivery_late,omitempty"`
	DeliveredAt      int64               `json:"delivered_at,omitempty"`
	CreatedAt        int64               `json:"created_at,omitempty"`
	UpdatedAt        int64               `json:"updated_at,omitempty"`
}

// OrdersPage is one paginated page of OLX Delivery orders.
type OrdersPage struct {
	Role     string          `json:"role,omitempty"`
	Orders   []DeliveryOrder `json:"orders"`
	Page     int             `json:"page"`
	LastPage int             `json:"last_page"`
	PerPage  int             `json:"per_page"`
	Total    int             `json:"total"`
	// Filters echoes the normalized client-side filters, when any are set.
	Filters *OrderListQuery `json:"filters,omitempty"`
	// Scanned counts the orders read to apply the filters.
	Scanned int `json:"scanned_orders,omitempty"`
	// Truncated is true when the filter scan stopped before the last API page
	// (page cap reached, or enough matches for the requested page). Total and
	// LastPage are then lower bounds.
	Truncated bool `json:"truncated,omitempty"`
}

// OrderMutationResult summarizes an order confirmation or cancellation.
type OrderMutationResult struct {
	OrderID int            `json:"order_id"`
	Action  string         `json:"action"`
	Message string         `json:"message,omitempty"`
	Order   *DeliveryOrder `json:"order,omitempty"`
}

// ParseOrderRole normalizes an order role filter to "", "buying", or "selling".
func ParseOrderRole(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "", nil
	case "buying", "outgoing", "buyer":
		return "buying", nil
	case "selling", "incoming", "seller":
		return "selling", nil
	default:
		return "", fmt.Errorf("invalid order role %q: must be 'all', 'buying' (outgoing), or 'selling' (incoming)", raw)
	}
}

// MaxOrderListPage caps the requested page of an order list. Filtered lists
// are paged locally, so this also bounds the page offset arithmetic.
const MaxOrderListPage = 10000

// maxOrderQueryRunes mirrors the olx.ba orders page, which trims the search box to 100 characters.
const maxOrderQueryRunes = 100

// OrderListQuery selects and filters OLX Delivery orders.
//
// Role is sent to the API. State, Courier, Payment and Query are applied
// client-side, because api.olx.ba silently ignores query parameters it does
// not know, so a guessed server-side filter could return unfiltered orders.
type OrderListQuery struct {
	Role    string `json:"role,omitempty"`
	State   string `json:"state,omitempty"`
	Courier string `json:"courier,omitempty"`
	Payment string `json:"payment,omitempty"`
	Query   string `json:"query,omitempty"`
	Page    int    `json:"page,omitempty"`
}

// ParseOrderState normalizes an order state filter to "", "active", or "finished".
func ParseOrderState(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all", "sve":
		return "", nil
	case "active", "aktivne":
		return "active", nil
	case "finished", "zavrsene", "završene":
		return "finished", nil
	default:
		return "", fmt.Errorf("invalid order state %q: must be 'all', 'active', or 'finished'", raw)
	}
}

// ParseOrderCourier normalizes a courier filter to "", "bhp", "a2b", or "flex".
func ParseOrderCourier(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "", nil
	case "bhp", "bh-post", "bh post express", "bh-post-express":
		return "bhp", nil
	case "a2b":
		return "a2b", nil
	case "flex", "moja-dostava", "moja dostava":
		return "flex", nil
	default:
		return "", fmt.Errorf("invalid order courier %q: must be 'all', 'bhp' (BH Post Express), 'a2b', or 'flex' (Moja dostava)", raw)
	}
}

// ParseOrderPayment normalizes a payment filter to "", "card", or "cod".
func ParseOrderPayment(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "", nil
	case "card", "kartica", "karticno", "kartično":
		return "card", nil
	case "cod", "pickup", "pouzece", "pouzećem", "pouzecem", "pri preuzimanju":
		return "cod", nil
	default:
		return "", fmt.Errorf("invalid order payment %q: must be 'all', 'card', or 'cod' (cash on delivery)", raw)
	}
}

// Normalize validates every filter and returns the canonical query.
func (q OrderListQuery) Normalize() (OrderListQuery, error) {
	var err error
	out := q
	if out.Role, err = ParseOrderRole(q.Role); err != nil {
		return OrderListQuery{}, err
	}
	if out.State, err = ParseOrderState(q.State); err != nil {
		return OrderListQuery{}, err
	}
	if out.Courier, err = ParseOrderCourier(q.Courier); err != nil {
		return OrderListQuery{}, err
	}
	if out.Payment, err = ParseOrderPayment(q.Payment); err != nil {
		return OrderListQuery{}, err
	}
	out.Query = strings.TrimSpace(q.Query)
	if n := utf8.RuneCountInString(out.Query); n > maxOrderQueryRunes {
		return OrderListQuery{}, fmt.Errorf("order search query is %d characters; the limit is %d", n, maxOrderQueryRunes)
	}
	if out.Page <= 0 {
		out.Page = 1
	}
	if out.Page > MaxOrderListPage {
		return OrderListQuery{}, fmt.Errorf("order page %d is too large: the limit is %d", out.Page, MaxOrderListPage)
	}
	return out, nil
}

// HasFilters reports whether any client-side filter is set. Role is not one:
// the API applies it.
func (q OrderListQuery) HasFilters() bool {
	return q.State != "" || q.Courier != "" || q.Payment != "" || q.Query != ""
}

// OrderFinished reports whether an order status ID is terminal
// (4 delivered, 5 returned, 6 cancelled).
//
// Unverified: captured orders only carried status IDs 0-2. IDs 3-6 follow
// the stages the olx.ba orders page shows and may need correcting.
func OrderFinished(statusID int) bool {
	return statusID >= 4 && statusID <= 6
}

// OrderStage maps an order status ID to a stable stage name, following the
// stages the olx.ba orders page shows.
func OrderStage(statusID int) string {
	switch statusID {
	case 0:
		return "new"
	case 1:
		return "preparing"
	case 2, 3:
		return "in_transit"
	case 4:
		return "delivered"
	case 5:
		return "returned"
	case 6:
		return "cancelled"
	default:
		return "unknown"
	}
}

// OrderMatches reports whether o passes every client-side filter of a
// normalized query. Filters are ANDed. An order with no courier or no known
// payment method never matches a courier or payment filter.
func OrderMatches(o DeliveryOrder, q OrderListQuery) bool {
	switch q.State {
	case "active":
		if OrderFinished(o.Status.ID) {
			return false
		}
	case "finished":
		if !OrderFinished(o.Status.ID) {
			return false
		}
	}
	if q.Courier != "" && OrderCourier(o) != q.Courier {
		return false
	}
	if q.Payment != "" && o.PaymentMethod != q.Payment {
		return false
	}
	if q.Query != "" {
		needle := strings.ToLower(q.Query)
		fields := []string{strconv.Itoa(o.ID), o.CustomCode, o.TrackingNumber,
			o.Buyer.Username, o.Buyer.Name, o.Seller.Username, o.Seller.Name}
		for _, l := range o.Listings {
			fields = append(fields, l.Title)
		}
		found := false
		for _, f := range fields {
			if f != "" && strings.Contains(strings.ToLower(f), needle) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// OrderCourier returns the canonical courier ("bhp", "a2b", "flex") of an
// order, from its carrier label or else its title, or "" when unknown.
//
// Only the "bhp" label is confirmed from captured orders; "a2b" and "flex"
// labels are guesses, so the carrier title (e.g. "Moja dostava") is a fallback.
func OrderCourier(o DeliveryOrder) string {
	if o.Carrier == nil {
		return ""
	}
	for _, v := range []string{o.Carrier.Label, o.Carrier.Title} {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if c, err := ParseOrderCourier(v); err == nil && c != "" {
			return c
		}
	}
	return ""
}

// OrderMilestone is one step of an order's status history.
type OrderMilestone struct {
	Status      int    `json:"status"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Timestamp   int64  `json:"timestamp,omitempty"`
	At          string `json:"at,omitempty"`
	Current     bool   `json:"current"`
}

// OrderTracking is the shipment view of an OLX Delivery order (`Prati pošiljku`).
type OrderTracking struct {
	OrderID        int              `json:"order_id"`
	CustomCode     string           `json:"custom_code,omitempty"`
	Stage          string           `json:"stage"`
	Finished       bool             `json:"finished"`
	Status         OrderStatus      `json:"status"`
	Carrier        *OrderCarrier    `json:"carrier,omitempty"`
	TrackingNumber string           `json:"tracking_number,omitempty"`
	TrackingURL    string           `json:"tracking_url,omitempty"`
	Announcement   string           `json:"announcement,omitempty"`
	Milestones     []OrderMilestone `json:"milestones"`
	IsDelayed      bool             `json:"is_delayed,omitempty"`
	IsDeliveryLate bool             `json:"is_delivery_late,omitempty"`
	DeliveredAt    string           `json:"delivered_at,omitempty"`
	Listings       []OrderListing   `json:"listings,omitempty"`
	Source         string           `json:"source"`
}

// OrderTrackingSourcePIK marks tracking built from PIK's own order data.
const OrderTrackingSourcePIK = "pik_order"

func unixToRFC3339(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}

// BuildOrderTracking derives the shipment view from an order. Milestones are
// sorted by timestamp (zero timestamps last, input order kept among equals)
// and the last one is marked current.
func BuildOrderTracking(o DeliveryOrder) OrderTracking {
	ms := make([]OrderMilestone, 0, len(o.StatusUpdates))
	for _, u := range o.StatusUpdates {
		ms = append(ms, OrderMilestone{
			Status:      u.Status,
			Title:       u.Title,
			Description: strings.TrimSpace(u.Description),
			Timestamp:   u.Timestamp,
			At:          unixToRFC3339(u.Timestamp),
		})
	}
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i].Timestamp, ms[j].Timestamp
		if a <= 0 || b <= 0 {
			return a > 0 && b <= 0
		}
		return a < b
	})
	if len(ms) > 0 {
		ms[len(ms)-1].Current = true
	}
	return OrderTracking{
		OrderID:        o.ID,
		CustomCode:     o.CustomCode,
		Stage:          OrderStage(o.Status.ID),
		Finished:       OrderFinished(o.Status.ID),
		Status:         o.Status,
		Carrier:        o.Carrier,
		TrackingNumber: o.TrackingNumber,
		TrackingURL:    SafeHTTPURL(o.TrackingURL),
		Announcement:   o.ExternalIDText,
		Milestones:     ms,
		IsDelayed:      o.IsDelayed,
		IsDeliveryLate: o.IsDeliveryLate,
		DeliveredAt:    unixToRFC3339(o.DeliveredAt),
		Listings:       o.Listings,
		Source:         OrderTrackingSourcePIK,
	}
}

// SafeHTTPURL returns raw only when it is an absolute http(s) URL with a host;
// anything else (javascript:, mailto:, relative, scheme-relative) becomes "".
func SafeHTTPURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return s
	default:
		return ""
	}
}
