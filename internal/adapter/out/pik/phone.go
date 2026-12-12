package pik

// Gated seller phone reveal ("Prikaži broj").
//
// API contract (anonymous probing of api.olx.ba, December 2026):
//
//   - GET /listings/:id (public) embeds no phone number. It carries
//     user.settings.privacy.allow_view_phone (bool), user.phone_verified and
//     user.username.
//   - GET /users/:username/phone answers 401 "Niste prijavljeni." without a
//     token, while an unknown sibling path (/users/:username/<other>) answers
//     404, so the route exists for GET and requires login.
//     /listings/:id/phone answers 404.
//
// UNVERIFIED: the authenticated response body of /users/:username/phone was
// not captured. decodePhoneNumber accepts {"phone": ...}, {"phone_number":
// ...}, {"number": ...}, the same inside "data", or a bare JSON string.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// RevealListingPhone implements port.PikPhoneGateway.
func (c *Client) RevealListingPhone(ctx context.Context, listingID int) (domain.ListingPhone, error) {
	if listingID <= 0 {
		return domain.ListingPhone{}, fmt.Errorf("invalid listing id %d: must be positive", listingID)
	}
	body, err := c.get(ctx, fmt.Sprintf("%s/listings/%d", c.baseURL(), listingID))
	if err != nil {
		return domain.ListingPhone{}, fmt.Errorf("loading listing %d: %w", listingID, err)
	}
	res := domain.ListingPhone{ListingID: listingID}
	user := jsonObject(jsonObject(body)["user"])
	if user == nil {
		res.Status = domain.PhoneStatusUnavailable
		res.Message = "OLX.ba did not report a seller for this listing"
		return res, nil
	}
	res.SellerID = jsonInt(user["id"])
	res.SellerUsername = strings.TrimSpace(cleanText(jsonString(user["username"])))
	res.PhoneVerified = jsonBool(user["phone_verified"])
	privacy := jsonObject(jsonObject(user["settings"])["privacy"])
	if allow := jsonBool(privacy["allow_view_phone"]); allow != nil && !*allow {
		res.Status = domain.PhoneStatusHidden
		res.Message = "the seller has turned off phone number display; contact them through OLX.ba messages instead"
		return res, nil
	}
	if res.SellerUsername == "" {
		res.Status = domain.PhoneStatusUnavailable
		res.Message = "OLX.ba did not report the seller's username, so the number cannot be requested"
		return res, nil
	}
	u := fmt.Sprintf("%s/users/%s/phone", c.baseURL(), url.PathEscape(res.SellerUsername))
	raw, err := c.doAuthed(ctx, http.MethodGet, u, nil, true, true)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			res.Status = domain.PhoneStatusUnavailable
			res.Message = "OLX.ba has no phone number for this seller"
			return res, nil
		}
		return domain.ListingPhone{}, fmt.Errorf("revealing phone for listing %d: %w", listingID, err)
	}
	phone := decodePhoneNumber(raw)
	if phone == "" {
		res.Status = domain.PhoneStatusUnavailable
		res.Message = "OLX.ba returned no usable phone number"
		return res, nil
	}
	res.Status = domain.PhoneStatusAvailable
	res.Phone = phone
	return res, nil
}

// decodePhoneNumber extracts a phone number from the tolerated response
// shapes and returns "" when none looks like a phone number.
func decodePhoneNumber(body []byte) string {
	raw := json.RawMessage(strings.TrimSpace(string(body)))
	for depth := 0; depth < 2; depth++ {
		if s := jsonString(raw); s != "" {
			return normalizePhone(s)
		}
		obj := jsonObject(raw)
		if obj == nil {
			return ""
		}
		if v := jsonFirst(obj, "phone", "phone_number", "number", "mobile"); v != nil {
			if s := jsonString(v); s != "" {
				return normalizePhone(s)
			}
			if n := jsonInt(v); n != nil {
				return normalizePhone(fmt.Sprint(*n))
			}
		}
		raw = obj["data"]
		if raw == nil {
			return ""
		}
	}
	return ""
}

// normalizePhone keeps a value only when it reads as a phone number: digits
// with the usual separators and at least six digits.
func normalizePhone(s string) string {
	s = strings.TrimSpace(cleanText(s))
	digits := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '+' || r == ' ' || r == '-' || r == '/' || r == '(' || r == ')' || r == '.':
		default:
			return ""
		}
	}
	if digits < 6 || digits > 15 {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}
