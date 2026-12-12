package pik

// Promotions ("Promocije") of the authenticated user's listings.
//
// API contract (api.olx.ba, Bearer auth). Routes were probed anonymously on
// 2026-12-12: each answers 401 "Niste prijavljeni." (route exists, GET
// allowed), while /user/sponsores/active and /listings/sponsore/active
// answer 404. Payload shapes could not be captured without an account.
//
//	GET /user/sponsores?page=N           active sponsorships (UNVERIFIED: the route exists, but that it lists only active ones is a guess)
//	GET /listings/sponsore/scheduled     scheduled sponsorships (unpaginated?)
//	GET /user/sponsores/finished?page=N  finished sponsorships
//
// Each item is decoded tolerantly as either a sponsorship record
// ({id, listing:{id,title}, type|criterias{type,days,refresh_every},
// price, starts_at, sponsored_until, auto_renewal}) or a listing that embeds
// its sponsorship under sponsor_active / sponsor / sponsorship. Lists may be
// wrapped as {data:[...], meta:{current_page,last_page,per_page,total}}, a
// Laravel paginator, or a bare array.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// ListPromotions implements port.PikPromotionsGateway.
func (c *Client) ListPromotions(ctx context.Context, state string, page int) (domain.PromotionsPage, error) {
	state, err := domain.NormalizePromotionState(state)
	if err != nil {
		return domain.PromotionsPage{}, err
	}
	page, err = domain.ValidatePromotionsPage(page)
	if err != nil {
		return domain.PromotionsPage{}, err
	}
	result := domain.PromotionsPage{State: state, Promotions: []domain.Promotion{}, Page: page}

	var endpoint string
	switch state {
	case domain.PromotionStateActive:
		endpoint = c.baseURL() + "/user/sponsores?page=" + strconv.Itoa(page)
	case domain.PromotionStateScheduled:
		// UNVERIFIED: the scheduled list is assumed to be unpaginated, so
		// only page 1 is fetched; a paginated response is still honoured.
		endpoint = c.baseURL() + "/listings/sponsore/scheduled"
		if page > 1 {
			endpoint += "?page=" + strconv.Itoa(page)
		}
	case domain.PromotionStateFinished:
		endpoint = c.baseURL() + "/user/sponsores/finished?page=" + strconv.Itoa(page)
	}

	body, err := c.doAuthed(ctx, http.MethodGet, endpoint, nil, true, true)
	if err != nil {
		return domain.PromotionsPage{}, fmt.Errorf("list %s promotions: %w", state, err)
	}
	items, meta, err := decodeDataList(body)
	if err != nil {
		return domain.PromotionsPage{}, fmt.Errorf("decode %s promotions: %w", state, err)
	}
	return buildPromotionsPage(result, items, meta), nil
}

func buildPromotionsPage(result domain.PromotionsPage, items []json.RawMessage, meta *pageMeta) domain.PromotionsPage {
	if meta == nil {
		if result.Page > 1 {
			// Without pagination metadata a later page cannot be told apart
			// from page 1 (the API ignores unknown parameters), so report
			// an empty page instead of repeating page 1.
			one := 1
			result.LastPage = &one
			result.Warning = fmt.Sprintf("page %d is past last page 1", result.Page)
			return result
		}
		for _, raw := range items {
			if p, ok := decodePromotion(raw, result.State); ok {
				result.Promotions = append(result.Promotions, p)
			}
		}
		return result
	}
	// A meta block reports a real total, so 0 is meaningful there; last_page
	// and per_page of 0 mean the field was absent. A total of 0 beside items
	// means the field was absent too.
	if meta.Total > 0 || len(items) == 0 {
		total := meta.Total
		result.Total = &total
	}
	if meta.PerPage > 0 {
		per := meta.PerPage
		result.PerPage = &per
	}
	if meta.LastPage > 0 {
		last := meta.LastPage
		result.LastPage = &last
	}
	if result.LastPage != nil && result.Page > *result.LastPage {
		result.Warning = fmt.Sprintf("page %d is past last page %d", result.Page, *result.LastPage)
		return result
	}
	for _, raw := range items {
		if p, ok := decodePromotion(raw, result.State); ok {
			result.Promotions = append(result.Promotions, p)
		}
	}
	result.HasMore = result.LastPage != nil && result.Page < *result.LastPage
	return result
}

// UNVERIFIED: every key below is a guess from the sponsor_active block of
// GET /listings/:id and common Laravel names; no live payload was captured.
// decodePromotion maps one item; it returns false when the item carries
// neither a sponsorship id nor a listing id.
func decodePromotion(raw json.RawMessage, state string) (domain.Promotion, bool) {
	obj := jsonObject(raw)
	if obj == nil {
		return domain.Promotion{}, false
	}

	// Shape 1: a sponsorship record with an embedded listing.
	// Shape 2: a listing with an embedded sponsorship.
	listing := jsonObject(jsonFirst(obj, "listing", "article", "artikal"))
	sponsor := obj
	var sponsorID *int
	if listing == nil {
		if embedded := jsonObject(jsonFirst(obj, "sponsor_active", "sponsor", "sponsorship", "sponsore")); embedded != nil {
			listing = obj
			sponsor = embedded
			sponsorID = jsonInt(jsonFirst(embedded, "id"))
		} else {
			sponsorID = jsonInt(jsonFirst(obj, "id"))
		}
	} else {
		sponsorID = jsonInt(jsonFirst(obj, "id"))
	}

	p := domain.Promotion{ID: sponsorID, State: state}
	if listing != nil {
		p.ListingID = jsonInt(jsonFirst(listing, "id"))
		p.ListingTitle = cleanText(jsonString(jsonFirst(listing, "title", "name")))
	}
	if p.ListingID == nil {
		p.ListingID = jsonInt(jsonFirst(obj, "listing_id", "article_id"))
	}
	if p.ListingTitle == "" {
		p.ListingTitle = cleanText(jsonString(jsonFirst(obj, "listing_title", "title")))
	}
	if p.ID == nil && p.ListingID == nil {
		return domain.Promotion{}, false
	}
	if p.ListingID != nil {
		p.ListingURL = "https://olx.ba/artikal/" + strconv.Itoa(*p.ListingID)
	}

	criteria := jsonObject(jsonFirst(sponsor, "criterias", "criteria"))
	pick := func(keys ...string) json.RawMessage {
		if criteria != nil {
			if v := jsonFirst(criteria, keys...); v != nil {
				return v
			}
		}
		return jsonFirst(sponsor, keys...)
	}

	typeRaw := pick("type", "sponsor_type", "tier")
	if typeObj := jsonObject(typeRaw); typeObj != nil {
		p.Tier = jsonCount(jsonFirst(typeObj, "id", "value", "type"))
		p.TierLabel = jsonLabel(typeRaw)
	} else {
		p.Tier = jsonCount(typeRaw)
	}
	if p.TierLabel == "" {
		p.TierLabel = jsonLabel(pick("type_label", "type_title"))
	}
	p.Days = jsonInt(pick("days", "duration"))
	p.RefreshEvery = jsonCount(pick("refresh_every", "refresh"))
	p.StartsAt = jsonTimestamp(jsonFirst(sponsor, "starts_at", "start_at", "start_date", "scheduled_at", "scheduled_for", "sponsored_from", "from"))
	p.EndsAt = jsonTimestamp(jsonFirst(sponsor, "sponsored_until", "ends_at", "end_at", "end_date", "expires_at", "until", "to"))
	p.CreditCost = jsonFloat(jsonFirst(sponsor, "price", "total", "credits", "cost", "amount"))
	if p.CreditCost != nil && *p.CreditCost < 0 {
		p.CreditCost = nil
	}
	p.AutoRenewal = jsonBool(jsonFirst(sponsor, "auto_renewal", "auto_renew", "autorenewal"))
	return p, true
}
