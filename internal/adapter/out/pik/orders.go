package pik

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

const (
	maxOrderLookupPages = 20
	orderFilterPageSize = 20
)

type deliveryOrderDTO struct {
	ID             int     `json:"id"`
	CustomCode     string  `json:"custom_code"`
	TrackingNumber string  `json:"tracking_number"`
	TrackingURL    *string `json:"tracking_url"`
	ExternalID     int64   `json:"external_id"`
	ExternalIDText string  `json:"external_id_text"`
	Status         struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"status"`
	StatusUpdates []struct {
		Status      int    `json:"status"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Timestamp   int64  `json:"timestamp"`
	} `json:"status_updates"`
	DeliveryType *struct {
		ID          int    `json:"id"`
		Label       string `json:"label"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"delivery_type"`
	Buyer struct {
		ID       int    `json:"id"`
		Username string `json:"username"`
		Name     string `json:"name"`
		City     string `json:"city"`
		Avatar   string `json:"avatar"`
		Location *struct {
			Name string `json:"name"`
		} `json:"location"`
	} `json:"buyer"`
	Seller struct {
		ID       int    `json:"id"`
		Username string `json:"username"`
		Name     string `json:"name"`
		Avatar   string `json:"avatar"`
		Location *struct {
			Name string `json:"name"`
		} `json:"location"`
	} `json:"seller"`
	Listings []struct {
		ID           int      `json:"id"`
		Title        string   `json:"title"`
		Slug         string   `json:"slug"`
		DisplayPrice string   `json:"display_price"`
		Price        *float64 `json:"price"`
	} `json:"listings"`
	OriginalPrice         float64 `json:"original_price"`
	OriginalDeliveryPrice float64 `json:"original_delivery_price"`
	TotalPrice            string  `json:"total_price"`
	SellerPaysFee         bool    `json:"seller_pays_fee"`
	// Payment fields are unverified: no captured order carried one yet, so
	// every plausible shape is decoded tolerantly (see paymentMethodFromDTO).
	Payment          json.RawMessage `json:"payment"`
	PaymentType      json.RawMessage `json:"payment_type"`
	PaymentMethod    json.RawMessage `json:"payment_method"`
	CardPayment      json.RawMessage `json:"card_payment"`
	IsCardPayment    json.RawMessage `json:"is_card_payment"`
	Note             *string         `json:"note"`
	CanCancel        bool            `json:"can_cancel"`
	CanGenerateSlip  bool            `json:"can_generate_slip"`
	CanLeaveFeedback bool            `json:"can_leave_feedback"`
	HasFeedback      bool            `json:"has_feedback"`
	IsDelayed        bool            `json:"is_delayed"`
	IsDeliveryLate   bool            `json:"is_delivery_late"`
	DeliveredAt      int64           `json:"delivered_at"`
	CreatedAt        int64           `json:"created_at"`
	UpdatedAt        int64           `json:"updated_at"`
}

func parseLocalizedAmount(raw string, fallback float64) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, ",", ".")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fallback
	}
	return v
}

func (o deliveryOrderDTO) toDomain() domain.DeliveryOrder {
	trackingURL := ""
	if o.TrackingURL != nil {
		trackingURL = *o.TrackingURL
	}
	note := ""
	if o.Note != nil {
		note = *o.Note
	}
	var carrier *domain.OrderCarrier
	if o.DeliveryType != nil && (o.DeliveryType.ID > 0 || o.DeliveryType.Title != "") {
		carrier = &domain.OrderCarrier{
			ID:          o.DeliveryType.ID,
			Label:       o.DeliveryType.Label,
			Title:       o.DeliveryType.Title,
			Description: o.DeliveryType.Description,
		}
	}
	buyerCity := o.Buyer.City
	if buyerCity == "" && o.Buyer.Location != nil {
		buyerCity = o.Buyer.Location.Name
	}
	sellerCity := ""
	if o.Seller.Location != nil {
		sellerCity = o.Seller.Location.Name
	}
	updates := make([]domain.OrderStatusUpdate, 0, len(o.StatusUpdates))
	for _, u := range o.StatusUpdates {
		updates = append(updates, domain.OrderStatusUpdate{
			Status:      u.Status,
			Title:       u.Title,
			Description: u.Description,
			Timestamp:   u.Timestamp,
		})
	}
	listings := make([]domain.OrderListing, 0, len(o.Listings))
	for _, l := range o.Listings {
		u := ""
		if l.Slug != "" {
			u = "https://olx.ba/artikal/" + l.Slug
		} else if l.ID > 0 {
			u = fmt.Sprintf("https://olx.ba/artikal/%d", l.ID)
		}
		listings = append(listings, domain.OrderListing{
			ID:           l.ID,
			Title:        l.Title,
			Slug:         l.Slug,
			DisplayPrice: l.DisplayPrice,
			Price:        l.Price,
			URL:          u,
		})
	}
	total := parseLocalizedAmount(o.TotalPrice, o.OriginalPrice+o.OriginalDeliveryPrice)

	return domain.DeliveryOrder{
		ID:             o.ID,
		CustomCode:     o.CustomCode,
		TrackingNumber: o.TrackingNumber,
		TrackingURL:    domain.SafeHTTPURL(trackingURL),
		ExternalID:     o.ExternalID,
		ExternalIDText: o.ExternalIDText,
		Status: domain.OrderStatus{
			ID:          o.Status.ID,
			Title:       o.Status.Title,
			Description: o.Status.Description,
		},
		StatusUpdates: updates,
		Carrier:       carrier,
		Buyer: domain.OrderParty{
			ID:       o.Buyer.ID,
			Username: o.Buyer.Username,
			Name:     o.Buyer.Name,
			City:     buyerCity,
			Avatar:   o.Buyer.Avatar,
		},
		Seller: domain.OrderParty{
			ID:       o.Seller.ID,
			Username: o.Seller.Username,
			Name:     o.Seller.Name,
			City:     sellerCity,
			Avatar:   o.Seller.Avatar,
		},
		Listings:         listings,
		Price:            o.OriginalPrice,
		DeliveryPrice:    o.OriginalDeliveryPrice,
		TotalPrice:       total,
		PaymentMethod:    o.paymentMethod(),
		SellerPaysFee:    o.SellerPaysFee,
		Note:             note,
		CanCancel:        o.CanCancel,
		CanGenerateSlip:  o.CanGenerateSlip,
		CanLeaveFeedback: o.CanLeaveFeedback,
		HasFeedback:      o.HasFeedback,
		IsDelayed:        o.IsDelayed,
		IsDeliveryLate:   o.IsDeliveryLate,
		DeliveredAt:      o.DeliveredAt,
		CreatedAt:        o.CreatedAt,
		UpdatedAt:        o.UpdatedAt,
	}
}

type deliveryOrdersResponseDTO struct {
	Data []deliveryOrderDTO `json:"data"`
	Meta struct {
		CurrentPage int `json:"current_page"`
		LastPage    int `json:"last_page"`
		PerPage     int `json:"per_page"`
		Total       int `json:"total"`
	} `json:"meta"`
}

// listOrdersPage fetches one raw page of GET /delivery.
func (c *Client) listOrdersPage(ctx context.Context, role string, page int) (domain.OrdersPage, error) {
	if page <= 0 {
		page = 1
	}
	q := url.Values{"page": {strconv.Itoa(page)}}
	if role != "" {
		q.Set("role", role)
	}
	endpoint := c.baseURL() + "/delivery?" + q.Encode()

	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.OrdersPage{}, err
	}

	var resp deliveryOrdersResponseDTO
	if err := json.Unmarshal(body, &resp); err != nil {
		return domain.OrdersPage{}, fmt.Errorf("error decoding delivery orders JSON: %w", err)
	}

	orders := make([]domain.DeliveryOrder, 0, len(resp.Data))
	for _, item := range resp.Data {
		orders = append(orders, item.toDomain())
	}

	currentPage := resp.Meta.CurrentPage
	if currentPage <= 0 {
		currentPage = page
	}
	lastPage := resp.Meta.LastPage
	if lastPage <= 0 {
		lastPage = currentPage
	}

	return domain.OrdersPage{
		Role:     role,
		Orders:   orders,
		Page:     currentPage,
		LastPage: lastPage,
		PerPage:  resp.Meta.PerPage,
		Total:    resp.Meta.Total,
	}, nil
}

// ListOrders implements port.PikOrdersGateway.
//
// Without filters it returns the API page as is (one request). With filters
// it scans API pages, keeps matching orders, and pages the matches locally
// (orderFilterPageSize per page). api.olx.ba ignores unknown query parameters,
// so filters are never trusted to the server.
//
// The scan stops at the last API page, at maxOrderLookupPages, or as soon as
// it holds one match past the requested local page. In the last two cases
// Truncated is true and Total/LastPage are lower bounds.
func (c *Client) ListOrders(ctx context.Context, query domain.OrderListQuery) (domain.OrdersPage, error) {
	q, err := query.Normalize()
	if err != nil {
		return domain.OrdersPage{}, err
	}
	if !q.HasFilters() {
		return c.listOrdersPage(ctx, q.Role, q.Page)
	}

	// Matches needed to fill the requested page and prove a next one exists.
	// q.Page is capped by Normalize, so this cannot overflow.
	enough := q.Page*orderFilterPageSize + 1
	matches := make([]domain.DeliveryOrder, 0)
	scanned := 0
	truncated := false
	for page := 1; ; page++ {
		res, err := c.listOrdersPage(ctx, q.Role, page)
		if err != nil {
			return domain.OrdersPage{}, err
		}
		scanned += len(res.Orders)
		for _, o := range res.Orders {
			if domain.OrderMatches(o, q) {
				matches = append(matches, o)
			}
		}
		if page >= res.LastPage || len(res.Orders) == 0 {
			break
		}
		if page >= maxOrderLookupPages || len(matches) >= enough {
			truncated = true
			break
		}
	}

	lastPage := (len(matches) + orderFilterPageSize - 1) / orderFilterPageSize
	if lastPage < 1 {
		lastPage = 1
	}
	pageOrders := make([]domain.DeliveryOrder, 0, orderFilterPageSize)
	if q.Page <= lastPage {
		from := (q.Page - 1) * orderFilterPageSize
		to := min(from+orderFilterPageSize, len(matches))
		pageOrders = append(pageOrders, matches[from:to]...)
	}
	filters := q
	filters.Page = 0
	return domain.OrdersPage{
		Role:      q.Role,
		Orders:    pageOrders,
		Page:      q.Page,
		LastPage:  lastPage,
		PerPage:   orderFilterPageSize,
		Total:     len(matches),
		Filters:   &filters,
		Scanned:   scanned,
		Truncated: truncated,
	}, nil
}

// GetOrder implements port.PikOrdersGateway. The API has no per-order
// endpoint (GET /delivery/:id is 404), so it scans list pages.
func (c *Client) GetOrder(ctx context.Context, orderID int) (domain.DeliveryOrder, error) {
	if orderID <= 0 {
		return domain.DeliveryOrder{}, fmt.Errorf("order_id must be positive")
	}
	scanned := 0
	for page := 1; page <= maxOrderLookupPages; page++ {
		res, err := c.listOrdersPage(ctx, "", page)
		if err != nil {
			return domain.DeliveryOrder{}, err
		}
		scanned += len(res.Orders)
		for _, o := range res.Orders {
			if o.ID == orderID {
				return o, nil
			}
		}
		if page >= res.LastPage || len(res.Orders) == 0 {
			return domain.DeliveryOrder{}, orderNotFound(orderID, "")
		}
	}
	return domain.DeliveryOrder{}, orderNotFound(orderID, fmt.Sprintf(
		" in the first %d orders (lookup limit of %d pages reached; older orders cannot be looked up)", scanned, maxOrderLookupPages))
}

func orderNotFound(orderID int, scope string) error {
	return &port.APIError{
		Status:   http.StatusNotFound,
		Method:   http.MethodGet,
		Endpoint: "/delivery",
		Message:  fmt.Sprintf("delivery order %d not found%s", orderID, scope),
		Err:      port.ErrNotFound,
	}
}

// TrackOrder implements port.PikOrdersGateway. API errors pass through
// unchanged; only an order absent from the scanned pages is ErrNotFound.
func (c *Client) TrackOrder(ctx context.Context, orderID int) (domain.OrderTracking, error) {
	o, err := c.GetOrder(ctx, orderID)
	if err != nil {
		return domain.OrderTracking{}, err
	}
	return domain.BuildOrderTracking(o), nil
}

// ConfirmOrder implements port.PikOrdersGateway.
func (c *Client) ConfirmOrder(ctx context.Context, orderID int) (domain.OrderMutationResult, error) {
	if orderID <= 0 {
		return domain.OrderMutationResult{}, fmt.Errorf("order_id must be positive")
	}
	endpoint := fmt.Sprintf("%s/delivery/%d/confirm", c.baseURL(), orderID)
	body, err := c.doAuthed(ctx, http.MethodPost, endpoint, []byte("{}"), true, true)
	if err != nil {
		return domain.OrderMutationResult{}, err
	}
	return decodeOrderMutation(orderID, "confirm", body), nil
}

// CancelOrder implements port.PikOrdersGateway.
func (c *Client) CancelOrder(ctx context.Context, orderID int, reason string) (domain.OrderMutationResult, error) {
	if orderID <= 0 {
		return domain.OrderMutationResult{}, fmt.Errorf("order_id must be positive")
	}
	reqBody := map[string]any{}
	if r := strings.TrimSpace(reason); r != "" {
		reqBody["reason"] = r
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return domain.OrderMutationResult{}, fmt.Errorf("encode cancel order payload: %w", err)
	}
	endpoint := fmt.Sprintf("%s/delivery/%d/cancel", c.baseURL(), orderID)
	body, err := c.doAuthed(ctx, http.MethodPost, endpoint, payload, true, true)
	if err != nil {
		return domain.OrderMutationResult{}, err
	}
	return decodeOrderMutation(orderID, "cancel", body), nil
}

func decodeOrderMutation(orderID int, action string, body []byte) domain.OrderMutationResult {
	res := domain.OrderMutationResult{
		OrderID: orderID,
		Action:  action,
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return res
	}
	var env struct {
		Message string            `json:"message"`
		Data    *deliveryOrderDTO `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err == nil {
		res.Message = env.Message
		if env.Data != nil && env.Data.ID > 0 {
			o := env.Data.toDomain()
			res.Order = &o
		}
	}
	return res
}

// paymentMethod maps the (unverified) payment fields to "card", "cod" or "".
// It checks, in order: payment (object with card/type/method, or a string),
// payment_type, payment_method, card_payment, is_card_payment.
func (o deliveryOrderDTO) paymentMethod() string {
	if pm := paymentFromRaw(o.Payment); pm != "" {
		return pm
	}
	for _, raw := range []json.RawMessage{o.PaymentType, o.PaymentMethod} {
		if pm := paymentFromRaw(raw); pm != "" {
			return pm
		}
	}
	for _, raw := range []json.RawMessage{o.CardPayment, o.IsCardPayment} {
		var b *bool
		if len(raw) > 0 && json.Unmarshal(raw, &b) == nil && b != nil {
			if *b {
				return "card"
			}
			return "cod"
		}
	}
	return ""
}

func paymentFromRaw(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return paymentFromString(s)
	}
	var obj struct {
		Card   *bool  `json:"card"`
		Type   string `json:"type"`
		Method string `json:"method"`
		Label  string `json:"label"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	if obj.Card != nil {
		if *obj.Card {
			return "card"
		}
		return "cod"
	}
	for _, v := range []string{obj.Type, obj.Method, obj.Label} {
		if pm := paymentFromString(v); pm != "" {
			return pm
		}
	}
	return ""
}

// paymentFromString classifies a payment label by whole words, so "discard"
// is not "card". A label naming both a card word and a cash-on-delivery word
// (e.g. "kartično pri preuzimanju", card on delivery) is ambiguous: "".
func paymentFromString(s string) string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	card, cod := false, false
	for _, w := range words {
		switch w {
		case "card", "cards", "kartica", "karticom", "karticno", "kartično", "kartice":
			card = true
		case "cod", "cash", "gotovina", "gotovinom", "pouzece", "pouzeće", "pouzecem", "pouzećem", "preuzimanju":
			cod = true
		}
	}
	switch {
	case card && !cod:
		return "card"
	case cod && !card:
		return "cod"
	default:
		return ""
	}
}
