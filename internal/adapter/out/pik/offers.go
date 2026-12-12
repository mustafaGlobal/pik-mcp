package pik

// OLX.ba price offers ("Ponude") HTTP adapter.
//
// Raw API contract, as far as it could be established without an
// authenticated test account (anonymous route probing on 2026-12-12):
//
//   - GET  /conversations/:id/offer   VERIFIED route: anonymous GET answers
//     401 "Niste prijavljeni." while sibling paths (/conversations/:id/zzqq,
//     /conversations/:id/offer/accept, /offers, /listings/:id/offer(s),
//     /user/offers) answer 404, and Laravel answers 405 for a wrong method on an
//     existing path. The response shape is UNVERIFIED: the decoder accepts a
//     single offer object, {"data": {...}}, {"data": [...]}, a bare array,
//     null or an empty body (no offer yet).
//   - POST /conversations/:id/offer   UNVERIFIED method and body
//     {"price": <KM>}; it is the RESTful "store" sibling of the verified GET.
//   - PUT  /conversations/:id/offer   UNVERIFIED method and body
//     {"status": "accepted"|"declined"} for accept/decline; no separate
//     accept/decline route exists under /conversations/:id/offer/*.
//
// Offer fields are decoded tolerantly (id, price|amount|offer_price as number
// or "1.234,50" string, status as string/number/{title}, sender or user,
// listing or listing_id, timestamps as Unix s/ms, RFC3339 or Europe/Sarajevo
// "Y-m-d H:i:s"). Every field name below except "price" is a guess.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// offerDTO keeps every guessed field as raw JSON so that alternative names and
// types never fail the whole decode.
type offerDTO struct {
	ID             json.RawMessage `json:"id"`
	ConversationID json.RawMessage `json:"conversation_id"`
	ListingID      json.RawMessage `json:"listing_id"`  // UNVERIFIED
	Listing        json.RawMessage `json:"listing"`     // UNVERIFIED: {id, price}
	Price          json.RawMessage `json:"price"`       // UNVERIFIED
	Amount         json.RawMessage `json:"amount"`      // UNVERIFIED alternative
	OfferPrice     json.RawMessage `json:"offer_price"` // UNVERIFIED alternative
	Status         json.RawMessage `json:"status"`      // UNVERIFIED
	State          json.RawMessage `json:"state"`       // UNVERIFIED alternative
	SenderID       json.RawMessage `json:"sender_id"`   // UNVERIFIED
	UserID         json.RawMessage `json:"user_id"`     // UNVERIFIED alternative
	Sender         json.RawMessage `json:"sender"`      // UNVERIFIED: {id, username}
	User           json.RawMessage `json:"user"`        // UNVERIFIED alternative
	CreatedAt      json.RawMessage `json:"created_at"`
	UpdatedAt      json.RawMessage `json:"updated_at"`
}

func (d offerDTO) toDomain(conversationID int) domain.PriceOffer {
	o := domain.PriceOffer{ConversationID: conversationID}
	if id := rawInt(d.ID); id != nil {
		o.ID = *id
	}
	if cid := rawInt(d.ConversationID); cid != nil && *cid > 0 {
		o.ConversationID = *cid
	}
	o.ListingID = rawInt(d.ListingID)
	if obj := rawObject(d.Listing); obj != nil {
		if o.ListingID == nil {
			o.ListingID = rawInt(obj["id"])
		}
		o.ListingPrice = rawFloat(obj["price"])
	}
	for _, raw := range []json.RawMessage{d.Price, d.Amount, d.OfferPrice} {
		if p := rawFloat(raw); p != nil {
			o.Price = p
			break
		}
	}
	o.RawStatus = rawLabel(d.Status)
	if o.RawStatus == "" {
		o.RawStatus = rawLabel(d.State)
	}
	o.Status = domain.NormalizeOfferStatus(o.RawStatus)
	o.SenderID = rawInt(d.SenderID)
	if o.SenderID == nil {
		o.SenderID = rawInt(d.UserID)
	}
	for _, raw := range []json.RawMessage{d.Sender, d.User} {
		obj := rawObject(raw)
		if obj == nil {
			continue
		}
		if o.SenderID == nil {
			o.SenderID = rawInt(obj["id"])
		}
		if o.SenderUsername == "" {
			o.SenderUsername = sanitizeOfferText(rawString(obj["username"]))
		}
	}
	o.CreatedAt = rawTimestamp(d.CreatedAt)
	o.UpdatedAt = rawTimestamp(d.UpdatedAt)
	return o
}

// ListOffers implements port.PikOffersGateway.
func (c *Client) ListOffers(ctx context.Context, conversationID int) (domain.ConversationOffers, error) {
	if conversationID <= 0 {
		return domain.ConversationOffers{}, fmt.Errorf("conversation_id must be positive")
	}
	endpoint := fmt.Sprintf("%s/conversations/%d/offer", c.baseURL(), conversationID)
	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.ConversationOffers{}, fmt.Errorf("list offers for conversation %d: %w", conversationID, err)
	}
	offers, err := decodeOffers(conversationID, body)
	if err != nil {
		return domain.ConversationOffers{}, err
	}
	return domain.ConversationOffers{ConversationID: conversationID, Offers: offers}, nil
}

// SendOffer implements port.PikOffersGateway.
func (c *Client) SendOffer(ctx context.Context, input domain.CreateOfferInput) (domain.OfferMutationResult, error) {
	if err := input.Validate(); err != nil {
		return domain.OfferMutationResult{}, err
	}
	// UNVERIFIED: request body key "price".
	payload, err := json.Marshal(map[string]any{"price": input.Price})
	if err != nil {
		return domain.OfferMutationResult{}, fmt.Errorf("encode offer payload: %w", err)
	}
	endpoint := fmt.Sprintf("%s/conversations/%d/offer", c.baseURL(), input.ConversationID)
	body, err := c.doAuthed(ctx, http.MethodPost, endpoint, payload, true, true)
	if err != nil {
		return domain.OfferMutationResult{}, fmt.Errorf("send offer in conversation %d: %w", input.ConversationID, err)
	}
	return decodeOfferMutation(input.ConversationID, "send", body), nil
}

// AcceptOffer implements port.PikOffersGateway.
func (c *Client) AcceptOffer(ctx context.Context, conversationID int) (domain.OfferMutationResult, error) {
	return c.decideOffer(ctx, conversationID, domain.OfferDecisionAccept)
}

// DeclineOffer implements port.PikOffersGateway.
func (c *Client) DeclineOffer(ctx context.Context, conversationID int) (domain.OfferMutationResult, error) {
	return c.decideOffer(ctx, conversationID, domain.OfferDecisionDecline)
}

func (c *Client) decideOffer(ctx context.Context, conversationID int, decision string) (domain.OfferMutationResult, error) {
	if conversationID <= 0 {
		return domain.OfferMutationResult{}, fmt.Errorf("conversation_id must be positive")
	}
	if err := domain.ValidateOfferDecision(decision); err != nil {
		return domain.OfferMutationResult{}, err
	}
	// UNVERIFIED: PUT with {"status": "accepted"|"declined"}.
	status := "accepted"
	if decision == domain.OfferDecisionDecline {
		status = "declined"
	}
	payload, err := json.Marshal(map[string]string{"status": status})
	if err != nil {
		return domain.OfferMutationResult{}, fmt.Errorf("encode offer decision payload: %w", err)
	}
	endpoint := fmt.Sprintf("%s/conversations/%d/offer", c.baseURL(), conversationID)
	body, err := c.doAuthed(ctx, http.MethodPut, endpoint, payload, true, true)
	if err != nil {
		return domain.OfferMutationResult{}, fmt.Errorf("%s offer in conversation %d: %w", decision, conversationID, err)
	}
	return decodeOfferMutation(conversationID, decision, body), nil
}

func decodeOffers(conversationID int, body []byte) ([]domain.PriceOffer, error) {
	out := []domain.PriceOffer{}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return out, nil
	}
	if trimmed[0] == '{' {
		var env map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("error decoding offers JSON: %w", err)
		}
		if data, ok := env["data"]; ok {
			trimmed = bytes.TrimSpace(data)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return out, nil
			}
		}
	}
	switch trimmed[0] {
	case '[':
		var items []offerDTO
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("error decoding offers JSON: %w", err)
		}
		for _, it := range items {
			if o := it.toDomain(conversationID); offerHasContent(o) {
				out = append(out, o)
			}
		}
	case '{':
		var it offerDTO
		if err := json.Unmarshal(trimmed, &it); err != nil {
			return nil, fmt.Errorf("error decoding offers JSON: %w", err)
		}
		if o := it.toDomain(conversationID); offerHasContent(o) {
			out = append(out, o)
		}
	default:
		return nil, fmt.Errorf("error decoding offers JSON: unexpected payload %q", truncateForError(trimmed))
	}
	return out, nil
}

// offerHasContent drops envelopes such as {"message": "..."} that decode into
// an offer with no identifying data.
func offerHasContent(o domain.PriceOffer) bool {
	return o.ID > 0 || o.Price != nil || o.RawStatus != ""
}

func decodeOfferMutation(conversationID int, action string, body []byte) domain.OfferMutationResult {
	res := domain.OfferMutationResult{ConversationID: conversationID, Action: action}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return res
	}
	var env struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(trimmed, &env) == nil {
		res.Message = sanitizeOfferText(env.Message)
	}
	if offers, err := decodeOffers(conversationID, trimmed); err == nil && len(offers) > 0 {
		o := offers[0]
		res.Offer = &o
	}
	return res
}

func truncateForError(b []byte) string {
	const max = 80
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}

func rawObject(raw json.RawMessage) map[string]json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return nil
	}
	return obj
}

func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(bytes.TrimSpace(raw), &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// rawInt decodes a positive integer given as a JSON number or numeric string;
// anything else (null, 0, negative, garbage) is nil = unknown.
func rawInt(raw json.RawMessage) *int {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	s := string(trimmed)
	if trimmed[0] == '"' {
		s = rawString(trimmed)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}

// rawFloat decodes a JSON number, or a KM string such as "1.234,50 KM",
// "1234.5" or "120,00". It returns nil (unknown) for null, empty, or
// unparseable values.
func rawFloat(raw json.RawMessage) *float64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] != '"' {
		var f float64
		if json.Unmarshal(trimmed, &f) != nil {
			return nil
		}
		return &f
	}
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawString(trimmed)), "KM"))
	s = strings.ReplaceAll(s, " ", "")
	if s == "" {
		return nil
	}
	if strings.Contains(s, ",") || thousandsDots.MatchString(s) {
		// Bosnian formatting: "." groups thousands, "," is the decimal mark,
		// so "1.000" is one thousand, not one.
		s = strings.ReplaceAll(s, ".", "")
		s = strings.ReplaceAll(s, ",", ".")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}

// rawLabel turns a status given as a string, a number, or an object with a
// title/name/label into its raw label.
func rawLabel(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '"':
		return sanitizeOfferText(rawString(trimmed))
	case '{':
		obj := rawObject(trimmed)
		for _, k := range []string{"title", "name", "label", "status"} {
			if s := rawString(obj[k]); s != "" {
				return sanitizeOfferText(s)
			}
		}
		return ""
	default:
		var n json.Number
		if json.Unmarshal(trimmed, &n) == nil {
			return n.String()
		}
		return ""
	}
}

var thousandsDots = regexp.MustCompile(`^\d{1,3}(\.\d{3})+$`)

var sarajevo = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/Sarajevo"); err == nil {
		return loc
	}
	return time.FixedZone("CET", 3600)
}()

// rawTimestamp normalizes Unix seconds/milliseconds, RFC3339, and
// Europe/Sarajevo "Y-m-d H:i:s" timestamps to UTC RFC3339. Zero, null, and
// unparseable values become "" (never 1970).
func rawTimestamp(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		s := rawString(trimmed)
		if s == "" {
			return ""
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			if t.IsZero() || t.Unix() <= 0 {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		}
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, sarajevo); err == nil {
			if t.Unix() <= 0 {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unixToRFC3339(n)
		}
		return ""
	}
	var f float64
	if json.Unmarshal(trimmed, &f) != nil {
		return ""
	}
	return unixToRFC3339(int64(f))
}

func unixToRFC3339(n int64) string {
	if n <= 0 {
		return ""
	}
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC().Format(time.RFC3339)
	}
	return time.Unix(n, 0).UTC().Format(time.RFC3339)
}

// sanitizeOfferText strips control characters (terminal escapes) from text
// that OLX users can influence.
func sanitizeOfferText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}
