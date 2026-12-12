package pik

// PIK Shops directory and shop search.
//
// API contract (captured anonymously from api.olx.ba, December 2026):
//
//   - GET /shops/search?q=<name>[&city_id=<id>]&page=<n> (public) is the
//     shop-name search. q is required (422 "Unesite naziv trgovine." without
//     it). city_id narrows the result (proven: q=masine gave 25 shops, with
//     city_id=77 it gave 3). canton_id, category_id and per_page are ignored
//     (results unchanged and dropped from first_page_url). The body is a bare
//     Laravel paginator: {current_page, data: [...], last_page, per_page: 40,
//     total, ...}. Items:
//     {id, username, avatar, listings: <int>, package_id, package_name,
//     cover_image, medals: [{type, text, value?, url}]}.
//   - GET /shops?page=<n> (public) is the unfiltered directory, 50 per page,
//     {data: [{id, username, avatar, listings: null}], meta: {...}}. Every
//     filter parameter tried (q, search, keyword, name, username,
//     category_id, city_id, canton_id) is ignored, and the order changes
//     between requests.
//
// Shop payloads carry no location; the only location data is the city
// filter the caller passed.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

const shopDirectoryOrderWarning = "OLX.ba returns the shop directory in a changing order, so pages can repeat or skip shops; pass a name query for stable results"

// SearchShops implements port.PikShopsGateway.
func (c *Client) SearchShops(ctx context.Context, q domain.ShopSearchQuery) (domain.ShopsPage, error) {
	q, err := domain.NormalizeShopSearch(q)
	if err != nil {
		return domain.ShopsPage{}, err
	}
	var u string
	mode := domain.ShopModeDirectory
	if q.Query != "" {
		mode = domain.ShopModeSearch
		v := url.Values{}
		v.Set("q", q.Query)
		if q.CityID > 0 {
			v.Set("city_id", strconv.Itoa(q.CityID))
		}
		v.Set("page", strconv.Itoa(q.Page))
		u = c.baseURL() + "/shops/search?" + v.Encode()
	} else {
		u = c.baseURL() + "/shops?page=" + strconv.Itoa(q.Page)
	}
	body, err := c.get(ctx, u)
	if err != nil {
		return domain.ShopsPage{}, fmt.Errorf("searching shops: %w", err)
	}
	return buildShopsPage(body, q, mode)
}

func buildShopsPage(body []byte, q domain.ShopSearchQuery, mode string) (domain.ShopsPage, error) {
	items, meta, err := decodeDataList(body)
	if err != nil {
		return domain.ShopsPage{}, fmt.Errorf("decoding shops: %w", err)
	}
	page := domain.ShopsPage{
		Mode:  mode,
		Query: q.Query,
		Shops: []domain.Shop{},
		Page:  q.Page,
	}
	if q.CityID > 0 {
		id := q.CityID
		page.CityID = &id
	}
	for _, raw := range items {
		shop, ok := decodeShop(raw)
		if !ok {
			continue
		}
		if q.CityID > 0 {
			id := q.CityID
			shop.CityID = &id
		}
		page.Shops = append(page.Shops, shop)
	}
	var warnings []string
	if mode == domain.ShopModeDirectory {
		warnings = append(warnings, shopDirectoryOrderWarning)
	}
	if meta != nil {
		if meta.LastPage > 0 {
			lp := meta.LastPage
			page.LastPage = &lp
		}
		if meta.PerPage > 0 {
			pp := meta.PerPage
			page.PerPage = &pp
		}
		if meta.Total > 0 || len(items) == 0 {
			t := meta.Total
			page.Total = &t
		}
		page.HasMore = meta.LastPage > q.Page
		if meta.LastPage > 0 && q.Page > meta.LastPage {
			page.Shops = []domain.Shop{}
			page.HasMore = false
			warnings = append(warnings, fmt.Sprintf("page %d is past last page %d", q.Page, meta.LastPage))
		}
	} else if q.Page > 1 && len(page.Shops) == 0 {
		warnings = append(warnings, fmt.Sprintf("page %d is past last page 1", q.Page))
	}
	page.Warning = strings.Join(warnings, "; ")
	return page, nil
}

func decodeShop(raw json.RawMessage) (domain.Shop, bool) {
	obj := jsonObject(raw)
	if obj == nil {
		return domain.Shop{}, false
	}
	id := jsonInt(obj["id"])
	username := strings.TrimSpace(cleanText(jsonString(obj["username"])))
	if id == nil || username == "" {
		return domain.Shop{}, false
	}
	shop := domain.Shop{
		ID:           *id,
		Username:     username,
		ProfileURL:   "https://olx.ba/profil/" + url.PathEscape(username),
		Avatar:       httpURL(jsonString(obj["avatar"])),
		CoverImage:   httpURL(jsonString(obj["cover_image"])),
		Package:      strings.TrimSpace(cleanText(jsonString(obj["package_name"]))),
		PackageID:    jsonInt(obj["package_id"]),
		ListingCount: jsonCount(obj["listings"]),
		Badges:       []domain.ShopBadge{},
	}
	medalsRaw, hasMedals := obj["medals"]
	var medals []json.RawMessage
	if hasMedals {
		_ = json.Unmarshal(medalsRaw, &medals)
	}
	if hasMedals && medals != nil {
		f := false
		phone, addr, reg := f, f, f
		for _, m := range medals {
			mo := jsonObject(m)
			if mo == nil {
				continue
			}
			typ := strings.ToLower(strings.TrimSpace(cleanText(jsonString(mo["type"]))))
			if typ == "" {
				continue
			}
			badge := domain.ShopBadge{
				Type:  typ,
				Label: strings.TrimSpace(cleanText(jsonString(mo["text"]))),
				Value: jsonCount(mo["value"]),
			}
			shop.Badges = append(shop.Badges, badge)
			switch typ {
			case "verification":
				phone = true
			case "address":
				addr = true
			case "registered_shop":
				reg = true
			case "years":
				shop.YearsOnPik = badge.Value
			case "delivery":
				shop.CompletedDeliveries = badge.Value
			}
		}
		shop.PhoneEmailVerified = &phone
		shop.AddressVerified = &addr
		shop.RegisteredMerchant = &reg
	}
	return shop, true
}
