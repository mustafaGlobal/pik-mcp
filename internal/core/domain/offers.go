package domain

import (
	"fmt"
	"math"
	"strings"
	"unicode"
)

// Normalized price-offer states. OLX.ba's raw label is always preserved in
// PriceOffer.RawStatus; Status is only set when the label maps to exactly one
// of these values, otherwise it is OfferStatusUnknown.
const (
	OfferStatusPending   = "pending"
	OfferStatusAccepted  = "accepted"
	OfferStatusDeclined  = "declined"
	OfferStatusExpired   = "expired"
	OfferStatusCancelled = "cancelled"
	OfferStatusUnknown   = "unknown"
)

// Offer decisions a seller (or buyer, for counter-offers) can take on the
// pending offer of a conversation.
const (
	OfferDecisionAccept  = "accept"
	OfferDecisionDecline = "decline"
)

// MaxOfferPrice bounds offer prices so a typo (or an LLM hallucination) can
// never submit an absurd amount. OLX.ba listings are priced in KM.
const MaxOfferPrice = 100_000_000

// PriceOffer is one OLX.ba price offer ("Ponuda") attached to a buyer-seller
// conversation. Nullable API fields are pointers: nil means OLX did not report
// the value, not zero.
type PriceOffer struct {
	ID             int      `json:"id"`
	ConversationID int      `json:"conversation_id"`
	ListingID      *int     `json:"listing_id"`
	Price          *float64 `json:"price"`
	ListingPrice   *float64 `json:"listing_price"`
	Status         string   `json:"status"`
	RawStatus      string   `json:"raw_status,omitempty"`
	SenderID       *int     `json:"sender_id"`
	SenderUsername string   `json:"sender_username,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

// ConversationOffers lists the price offers known for one conversation.
// Offers is always encoded as a JSON array (never null).
type ConversationOffers struct {
	ConversationID int          `json:"conversation_id"`
	Offers         []PriceOffer `json:"offers"`
}

// CreateOfferInput is the validated payload for sending a price offer inside
// an existing conversation.
type CreateOfferInput struct {
	ConversationID int     `json:"conversation_id"`
	Price          float64 `json:"price"`
}

// Validate rejects non-positive, non-finite, and absurd prices, and requires a
// positive conversation ID, before any HTTP call is made.
func (in CreateOfferInput) Validate() error {
	if in.ConversationID <= 0 {
		return fmt.Errorf("conversation_id must be positive")
	}
	if math.IsNaN(in.Price) || math.IsInf(in.Price, 0) {
		return fmt.Errorf("price must be a finite number")
	}
	if in.Price <= 0 {
		return fmt.Errorf("price must be positive (got %v)", in.Price)
	}
	if in.Price > MaxOfferPrice {
		return fmt.Errorf("price must not exceed %d KM (got %v)", MaxOfferPrice, in.Price)
	}
	return nil
}

// OfferMutationResult reports the outcome of sending, accepting, or declining
// an offer. Offer is nil when OLX answers with only a message.
type OfferMutationResult struct {
	ConversationID int         `json:"conversation_id"`
	Action         string      `json:"action"`
	Message        string      `json:"message,omitempty"`
	Offer          *PriceOffer `json:"offer"`
}

// ValidateOfferDecision accepts only "accept" or "decline".
func ValidateOfferDecision(decision string) error {
	switch decision {
	case OfferDecisionAccept, OfferDecisionDecline:
		return nil
	default:
		return fmt.Errorf("invalid offer decision %q: must be %q or %q", decision, OfferDecisionAccept, OfferDecisionDecline)
	}
}

var offerStatusTokens = map[string]string{
	"pending":    OfferStatusPending,
	"waiting":    OfferStatusPending,
	"open":       OfferStatusPending,
	"cekanju":    OfferStatusPending,
	"cekanje":    OfferStatusPending,
	"accepted":   OfferStatusAccepted,
	"prihvacena": OfferStatusAccepted,
	"prihvaceno": OfferStatusAccepted,
	"prihvacen":  OfferStatusAccepted,
	"declined":   OfferStatusDeclined,
	"rejected":   OfferStatusDeclined,
	"odbijena":   OfferStatusDeclined,
	"odbijeno":   OfferStatusDeclined,
	"odbijen":    OfferStatusDeclined,
	"expired":    OfferStatusExpired,
	"istekla":    OfferStatusExpired,
	"isteklo":    OfferStatusExpired,
	"cancelled":  OfferStatusCancelled,
	"canceled":   OfferStatusCancelled,
	"withdrawn":  OfferStatusCancelled,
	"otkazana":   OfferStatusCancelled,
	"povucena":   OfferStatusCancelled,
}

var offerNegationTokens = map[string]bool{"not": true, "ne": true, "nije": true, "no": true}

// NormalizeOfferStatus maps a raw OLX offer label to one of the OfferStatus*
// constants by matching whole tokens (never substrings). Labels that match no
// state, match more than one state, or contain a negation return
// OfferStatusUnknown.
func NormalizeOfferStatus(raw string) string {
	found := ""
	for _, tok := range strings.FieldsFunc(foldBosnian(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if offerNegationTokens[tok] {
			return OfferStatusUnknown
		}
		st, ok := offerStatusTokens[tok]
		if !ok {
			continue
		}
		if found != "" && found != st {
			return OfferStatusUnknown
		}
		found = st
	}
	if found == "" {
		return OfferStatusUnknown
	}
	return found
}

func foldBosnian(s string) string {
	return strings.NewReplacer("č", "c", "ć", "c", "š", "s", "ž", "z", "đ", "dj").Replace(strings.ToLower(s))
}
