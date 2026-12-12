package domain

// Phone reveal outcomes reported in ListingPhone.Status.
const (
	// PhoneStatusAvailable means OLX.ba returned a number.
	PhoneStatusAvailable = "available"
	// PhoneStatusHidden means the seller turned off phone display.
	PhoneStatusHidden = "hidden"
	// PhoneStatusUnavailable means OLX.ba returned no usable number.
	PhoneStatusUnavailable = "unavailable"
)

// ListingPhone is the result of revealing a listing seller's phone number
// ("Prikaži broj").
type ListingPhone struct {
	ListingID      int    `json:"listing_id"`
	SellerID       *int   `json:"seller_id"`
	SellerUsername string `json:"seller_username,omitempty"`
	Status         string `json:"status"`
	// Phone is set only when Status is "available".
	Phone string `json:"phone,omitempty"`
	// PhoneVerified mirrors the seller's phone verification flag; null when
	// the listing did not report it.
	PhoneVerified *bool  `json:"phone_verified"`
	Message       string `json:"message,omitempty"`
}
