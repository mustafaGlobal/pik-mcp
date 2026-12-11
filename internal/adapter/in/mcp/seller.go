package mcp

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

type myListingsArgs struct {
	State    string   `json:"state,omitempty" jsonschema:"inventory state: 'active' (default), 'finished', 'inactive', 'expired', or 'hidden'"`
	Page     int      `json:"page,omitempty" jsonschema:"result page, 1-based"`
	AllPages bool     `json:"all_pages,omitempty" jsonschema:"fetch multiple pages (bounded by max_pages)"`
	MaxPages int      `json:"max_pages,omitempty" jsonschema:"page bound for all_pages (default 10, max 50)"`
	Fields   []string `json:"fields,omitempty" jsonschema:"optional list of fields to project per item"`
	Compact  *bool    `json:"compact,omitempty" jsonschema:"omit null/empty fields and image URL arrays (default true; set false or full=true for full schema)"`
	Full     bool     `json:"full,omitempty" jsonschema:"return full uncompacted items including null fields and image URLs"`
}

type sponsorPriceArgs struct {
	ID           int      `json:"id" jsonschema:"listing ID to price sponsorship for"`
	Type         int      `json:"type" jsonschema:"sponsorship type: 0, 1, or 2"`
	Days         int      `json:"days" jsonschema:"duration in days: 1, 2, 3, 5, 7, 14, 21, or 30"`
	RefreshEvery int      `json:"refresh_every,omitempty" jsonschema:"auto-refresh interval in hours: 0 (none), 3, 6, 8, or 24"`
	Locations    []string `json:"locations,omitempty" jsonschema:"optional extra placement locations, e.g. ['homepage']"`
}

type sponsorListingArgs struct {
	ID            int      `json:"id" jsonschema:"listing ID to sponsor (spends real PIK credits)"`
	Type          int      `json:"type" jsonschema:"sponsorship type: 0, 1, or 2"`
	Days          int      `json:"days" jsonschema:"duration in days: 1, 2, 3, 5, 7, 14, 21, or 30"`
	RefreshEvery  int      `json:"refresh_every,omitempty" jsonschema:"auto-refresh interval in hours: 0 (none), 3, 6, 8, or 24"`
	Locations     []string `json:"locations,omitempty" jsonschema:"optional extra placement locations, e.g. ['homepage']"`
	Confirm       bool     `json:"confirm,omitempty" jsonschema:"must be true to confirm spending real PIK credits after reviewing the price breakdown"`
	ExpectedTotal *float64 `json:"expected_total,omitempty" jsonschema:"optional expected total in KM from get_sponsor_price; aborts if live price differs"`
}

type writeListingArgs struct {
	ID               int                            `json:"id,omitempty" jsonschema:"listing ID (required for update_listing)"`
	Title            string                         `json:"title,omitempty" jsonschema:"listing title (required on create)"`
	Description      string                         `json:"description,omitempty" jsonschema:"full listing description"`
	ShortDescription string                         `json:"short_description,omitempty" jsonschema:"short summary description"`
	CategoryID       int                            `json:"category_id,omitempty" jsonschema:"category ID (required on create)"`
	BrandID          int                            `json:"brand_id,omitempty" jsonschema:"brand ID from list_brands"`
	ModelID          int                            `json:"model_id,omitempty" jsonschema:"model ID from list_models"`
	Price            *float64                       `json:"price,omitempty" jsonschema:"listing price in KM"`
	PriceByAgreement *bool                          `json:"price_by_agreement,omitempty" jsonschema:"true for 'Po dogovoru'"`
	ShowPrice        *bool                          `json:"show_price,omitempty" jsonschema:"whether to show numeric price"`
	ListingType      string                         `json:"listing_type,omitempty" jsonschema:"'sell', 'buy', or 'rent'"`
	State            string                         `json:"state,omitempty" jsonschema:"item condition: 'new' or 'used'"`
	CityID           int                            `json:"city_id,omitempty" jsonschema:"city ID from list_cities"`
	CantonID         int                            `json:"canton_id,omitempty" jsonschema:"canton ID from list_locations"`
	CountryID        int                            `json:"country_id,omitempty" jsonschema:"country ID from list_countries"`
	Address          string                         `json:"address,omitempty" jsonschema:"street or neighborhood address"`
	Available        *bool                          `json:"available,omitempty" jsonschema:"availability flag"`
	Quantity         *int                           `json:"quantity,omitempty" jsonschema:"available quantity"`
	SkuNumber        string                         `json:"sku_number,omitempty" jsonschema:"seller SKU reference"`
	Shipping         string                         `json:"shipping,omitempty" jsonschema:"shipping details"`
	FreeDelivery     *bool                          `json:"free_delivery,omitempty" jsonschema:"whether delivery is free"`
	Attributes       []domain.ListingAttributeInput `json:"attributes,omitempty" jsonschema:"raw validated {id, value} pairs from list_attributes"`
	Attrs            []string                       `json:"attrs,omitempty" jsonschema:"human-readable CODE:VALUE attribute strings (resolved via category_id)"`
	Extra            map[string]any                 `json:"extra,omitempty" jsonschema:"optional extra PIK JSON fields"`
	Confirm          bool                           `json:"confirm,omitempty" jsonschema:"must be true when creating a listing or switching to a paid category (listing_fee > 0)"`
}

type listingIDArgs struct {
	ID int `json:"id" jsonschema:"listing ID"`
}

type publishListingArgs struct {
	ID      int  `json:"id" jsonschema:"DRAFT listing ID to publish"`
	Confirm bool `json:"confirm,omitempty" jsonschema:"must be true when publishing a listing in a paid category (listing_fee > 0)"`
}

type confirmListingIDArgs struct {
	ID      int  `json:"id" jsonschema:"listing ID"`
	Confirm bool `json:"confirm,omitempty" jsonschema:"must be true to confirm irreversible deletion"`
}

type uploadImagesArgs struct {
	ID      int      `json:"id" jsonschema:"listing ID"`
	Sources []string `json:"sources" jsonschema:"local image file paths or http(s):// image URLs (max 15 MB per image; jpeg/png/webp/avif/heic)"`
}

type deleteImageArgs struct {
	ID      int    `json:"id" jsonschema:"listing ID"`
	ImageID string `json:"image_id" jsonschema:"image ID to delete"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to confirm permanent image deletion"`
}

type mainImageArgs struct {
	ID      int    `json:"id" jsonschema:"listing ID"`
	ImageID string `json:"image_id" jsonschema:"image ID to promote to cover image"`
}

type discountArgs struct {
	ID      int     `json:"id" jsonschema:"listing ID"`
	Price   float64 `json:"price" jsonschema:"new final discounted price in KM (not the discount delta)"`
	Days    int     `json:"days" jsonschema:"discount duration in days: 3, 7, or 30"`
	Confirm bool    `json:"confirm,omitempty" jsonschema:"must be true to confirm setting a paid promotional discount (spends real PIK credits)"`
}

type bulkRefreshArgs struct {
	FreeOnly      *bool  `json:"free_only,omitempty" jsonschema:"strictly cap at remaining free refresh quota (default true)"`
	CategoryID    int    `json:"category_id,omitempty" jsonschema:"optional category ID filter"`
	TitleContains string `json:"title_contains,omitempty" jsonschema:"optional case-insensitive title substring filter"`
	MinAgeHours   int    `json:"min_age_hours,omitempty" jsonschema:"only refresh listings last bumped at least this many hours ago"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum number of listings to refresh in this run"`
	Confirm       bool   `json:"confirm,omitempty" jsonschema:"false (default) returns a dry-run preview; set true to execute refreshes"`
	StopOnError   bool   `json:"stop_on_error,omitempty" jsonschema:"stop immediately on the first failed refresh"`
}

type bulkPriceArgs struct {
	IDs           []int   `json:"ids,omitempty" jsonschema:"explicit listing IDs to update (combine with or omit category_id/title_contains)"`
	CategoryID    int     `json:"category_id,omitempty" jsonschema:"optional category ID filter across your active listings"`
	TitleContains string  `json:"title_contains,omitempty" jsonschema:"optional case-insensitive title substring filter across your active listings"`
	Mode          string  `json:"mode" jsonschema:"price adjustment mode: 'percent' (e.g. -10 for -10%), 'fixed' (KM delta, e.g. -50), or 'set' (exact KM price)"`
	Amount        float64 `json:"amount" jsonschema:"adjustment amount (percentage delta, KM delta, or exact KM price)"`
	Limit         int     `json:"limit,omitempty" jsonschema:"maximum number of listings to process (default 100, max 500)"`
	Confirm       bool    `json:"confirm,omitempty" jsonschema:"false (default) returns a dry-run old->new price preview; set true to apply updates"`
	StopOnError   bool    `json:"stop_on_error,omitempty" jsonschema:"stop immediately on the first failed update"`
}

type autoRefreshArgs struct {
	MinAge       string `json:"min_age,omitempty" jsonschema:"minimum age since last bump before a listing is eligible, e.g. '24h' (default), '48h', or '7d'"`
	ReserveFree  int    `json:"reserve_free,omitempty" jsonschema:"number of free refreshes to keep untouched for manual use (default 0)"`
	MaxRefreshes int    `json:"max_refreshes,omitempty" jsonschema:"maximum number of listings to refresh in this pass (0 = unlimited up to free quota minus reserve_free)"`
	CategoryIDs  []int  `json:"category_ids,omitempty" jsonschema:"optional category ID filter; only consider active listings in these categories"`
	IncludeIDs   []int  `json:"include_ids,omitempty" jsonschema:"optional explicit listing IDs to consider"`
	ExcludeIDs   []int  `json:"exclude_ids,omitempty" jsonschema:"optional listing IDs to never auto-refresh"`
	Window       string `json:"window,omitempty" jsonschema:"optional local time-of-day window HH:MM-HH:MM (e.g. '08:00-21:00'); skips pass with zero API calls when outside window"`
	DryRun       *bool  `json:"dry_run,omitempty" jsonschema:"preview eligible listings and planned refreshes without calling PUT /listings/:id/refresh (default true; set false to execute)"`
}

type syncCatalogArgs struct {
	Items         []service.CatalogRow `json:"items,omitempty" jsonschema:"structured catalog rows to reconcile against your active and inactive listings by SKU (mutually exclusive with file)"`
	File          string               `json:"file,omitempty" jsonschema:"local path to a CSV, JSON, or JSONL catalog file (local/stdio mode only; mutually exclusive with items)"`
	DryRun        *bool                `json:"dry_run,omitempty" jsonschema:"preview create/update/finish/skip diff without mutating PIK (default true; set false with confirm=true to apply)"`
	Confirm       bool                 `json:"confirm,omitempty" jsonschema:"must be true when dry_run=false to apply catalog mutations, finishes, or paid-category creates/publishes"`
	Publish       bool                 `json:"publish,omitempty" jsonschema:"publish newly created DRAFT listings (and upload listed images)"`
	AllowPublish  bool                 `json:"allow_publish,omitempty" jsonschema:"allow updating existing DRAFT/inactive listings (PUT auto-publishes them on PIK)"`
	FinishMissing bool                 `json:"finish_missing,omitempty" jsonschema:"mark active SKU-bearing listings absent from the catalog as finished/sold"`
	StopOnError   bool                 `json:"stop_on_error,omitempty" jsonschema:"abort remaining items on first API error"`
}

type bulkLifecycleArgs struct {
	Action      string `json:"action" jsonschema:"lifecycle action to apply across ids: 'hide', 'unhide', 'finish', or 'delete'"`
	IDs         []int  `json:"ids" jsonschema:"listing IDs to mutate"`
	DryRun      *bool  `json:"dry_run,omitempty" jsonschema:"preview planned lifecycle mutations without calling PIK API (default true; set false to execute)"`
	Confirm     bool   `json:"confirm,omitempty" jsonschema:"must be true when action='delete' and dry_run=false to confirm irreversible bulk deletion"`
	StopOnError bool   `json:"stop_on_error,omitempty" jsonschema:"stop immediately on the first failed mutation"`
}

type bulkDiscountArgs struct {
	IDs         []int    `json:"ids" jsonschema:"listing IDs to apply the promotional discount to"`
	Percent     *float64 `json:"percent,omitempty" jsonschema:"percentage off each listing's current price (0 < percent < 100, mutually exclusive with price)"`
	Price       *float64 `json:"price,omitempty" jsonschema:"exact new final discounted price in KM for all listed IDs (mutually exclusive with percent)"`
	Days        int      `json:"days" jsonschema:"discount duration in days: 3, 7, or 30"`
	DryRun      *bool    `json:"dry_run,omitempty" jsonschema:"preview planned discounted prices without spending PIK credits (default true; set false with confirm=true to execute)"`
	Confirm     bool     `json:"confirm,omitempty" jsonschema:"must be true when dry_run=false to confirm setting paid promotional discounts (spends real PIK credits)"`
	StopOnError bool     `json:"stop_on_error,omitempty" jsonschema:"stop immediately on the first failed discount"`
}

type cloneListingArgs struct {
	SourceID         int                            `json:"source_id" jsonschema:"source listing ID to duplicate"`
	Title            string                         `json:"title,omitempty" jsonschema:"optional title override"`
	Description      string                         `json:"description,omitempty" jsonschema:"optional full description override"`
	ShortDescription string                         `json:"short_description,omitempty" jsonschema:"optional short summary description override"`
	Price            *float64                       `json:"price,omitempty" jsonschema:"optional price override in KM"`
	PriceByAgreement *bool                          `json:"price_by_agreement,omitempty" jsonschema:"optional override for 'Po dogovoru'"`
	ShowPrice        *bool                          `json:"show_price,omitempty" jsonschema:"optional override for showing numeric price"`
	ListingType      string                         `json:"listing_type,omitempty" jsonschema:"optional listing type override: 'sell', 'buy', or 'rent'"`
	State            string                         `json:"state,omitempty" jsonschema:"optional condition override: 'new' or 'used'"`
	SkuNumber        string                         `json:"sku_number,omitempty" jsonschema:"optional seller SKU override"`
	Attributes       []domain.ListingAttributeInput `json:"attributes,omitempty" jsonschema:"optional raw {id, value} attribute overrides"`
	Attrs            []string                       `json:"attrs,omitempty" jsonschema:"optional CODE:VALUE attribute overrides (resolved via category)"`
	CopyImages       bool                           `json:"copy_images,omitempty" jsonschema:"re-upload images from the source listing to the new draft (default false)"`
	Publish          bool                           `json:"publish,omitempty" jsonschema:"immediately publish the cloned draft to active status (requires confirm=true)"`
	DryRun           bool                           `json:"dry_run,omitempty" jsonschema:"preview mapped ListingWriteInput and estimated category fee without mutating PIK"`
	Confirm          bool                           `json:"confirm,omitempty" jsonschema:"must be true when publish=true or when cloning into a paid category (listing_fee > 0)"`
}

type relistListingArgs struct {
	ID         int                            `json:"id" jsonschema:"expired, finished, inactive, or hidden listing ID to relist"`
	Title      string                         `json:"title,omitempty" jsonschema:"optional title override (used when relisting via clone-and-publish)"`
	Price      *float64                       `json:"price,omitempty" jsonschema:"optional price override in KM (used when relisting via clone-and-publish)"`
	Attributes []domain.ListingAttributeInput `json:"attributes,omitempty" jsonschema:"optional raw {id, value} attribute overrides"`
	Attrs      []string                       `json:"attrs,omitempty" jsonschema:"optional CODE:VALUE attribute overrides"`
	CopyImages *bool                          `json:"copy_images,omitempty" jsonschema:"copy source listing images when cloning (default true)"`
	DryRun     bool                           `json:"dry_run,omitempty" jsonschema:"preview relist strategy, mapped ListingWriteInput, and estimated category fee without mutating PIK"`
	Confirm    bool                           `json:"confirm,omitempty" jsonschema:"must be true when relisting publishes a listing or targets a paid category (listing_fee > 0)"`
}

func runWithAuth[T any](ctx context.Context, gateway port.PikGateway, req *mcpsdk.CallToolRequest, fn func(context.Context) (T, error)) (*mcpsdk.CallToolResult, T, error) {
	var zero T
	if ag, ok := port.AsAuthGateway(gateway); ok {
		if err := handleElicitInputResponse(ctx, ag, req); err != nil {
			return nil, zero, formatToolError(err)
		}
		ctx = attachElicitor(ctx, req)
	}
	res, err := fn(ctx)
	if err != nil {
		if elicitRes, ok := maybeElicitResult(err); ok {
			return elicitRes, zero, nil
		}
		return nil, zero, formatToolError(err)
	}
	return nil, res, nil
}

func fetchPagedListings(ctx context.Context, gateway port.PikGateway, page int, allPages bool, maxPages int, fetch func(int) (domain.SearchResult, error), filter domain.FilterReport) (domain.SearchDocument, error) {
	if page <= 0 {
		page = 1
	}
	if maxPages <= 0 {
		maxPages = 10
	}
	if maxPages > 50 {
		maxPages = 50
	}

	var ads []domain.Ad
	stats := domain.PageStats{CurrentPage: page}
	pages := 0
	for {
		res, err := fetch(page)
		if err != nil {
			return domain.SearchDocument{}, err
		}
		ads = append(ads, res.Ads...)
		pages++
		if pages == 1 {
			stats.Total = res.Meta.Total
			stats.Pages = res.Meta.LastPage
			stats.PerPage = res.Meta.PerPage
		}
		if !allPages || pages >= maxPages {
			break
		}
		if res.Meta.LastPage <= 0 || page >= res.Meta.LastPage || len(res.Ads) == 0 {
			break
		}
		page++
	}
	stats.Fetched = len(ads)
	enrichCityNames(ctx, gateway, ads)

	items := make([]domain.SearchItem, 0, len(ads))
	for _, ad := range ads {
		items = append(items, domain.NewSearchItem(ad, nil))
	}
	return domain.SearchDocument{
		SchemaVersion: domain.SchemaVersion,
		Items:         items,
		Meta:          stats,
		Filters:       []domain.FilterReport{filter},
	}, nil
}

func (a writeListingArgs) toDomain(ctx context.Context, gateway port.PikGateway) (domain.ListingWriteInput, error) {
	in := domain.ListingWriteInput{
		Title:            a.Title,
		Description:      a.Description,
		ShortDescription: a.ShortDescription,
		Price:            a.Price,
		PriceByAgreement: a.PriceByAgreement,
		ShowPrice:        a.ShowPrice,
		ListingType:      a.ListingType,
		State:            a.State,
		Address:          a.Address,
		Available:        a.Available,
		Quantity:         a.Quantity,
		SkuNumber:        a.SkuNumber,
		Shipping:         a.Shipping,
		FreeDelivery:     a.FreeDelivery,
		Attributes:       append([]domain.ListingAttributeInput{}, a.Attributes...),
		Extra:            a.Extra,
	}
	if a.CategoryID > 0 {
		v := a.CategoryID
		in.CategoryID = &v
	}
	if a.BrandID > 0 {
		v := a.BrandID
		in.BrandID = &v
	}
	if a.ModelID > 0 {
		v := a.ModelID
		in.ModelID = &v
	}
	if a.CityID > 0 {
		v := a.CityID
		in.CityID = &v
	}
	if a.CantonID > 0 {
		v := a.CantonID
		in.CantonID = &v
	}
	if a.CountryID > 0 {
		v := a.CountryID
		in.CountryID = &v
	}

	if len(domain.SplitAttributeSpecs(a.Attrs)) > 0 {
		var resolved []domain.ListingAttributeInput
		var err error
		if a.CategoryID > 0 {
			attrs, loadErr := gateway.CategoryAttributes(ctx, a.CategoryID)
			if loadErr != nil {
				return domain.ListingWriteInput{}, fmt.Errorf("loading attributes of category %d: %w", a.CategoryID, loadErr)
			}
			resolved, err = domain.ResolveWriteAttributes(domain.AttributeSetFor(a.CategoryID, attrs), a.Attrs)
		} else {
			resolved, err = domain.ParseNumericWriteAttributes(a.Attrs)
		}
		if err != nil {
			return domain.ListingWriteInput{}, err
		}
		in.Attributes = append(in.Attributes, resolved...)
	}
	return in, nil
}

func registerAccountReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_me",
		Title:       "Get authenticated PIK account",
		Description: "Fetch the currently authenticated PIK user profile, verification flags, and PIK credit balance. Uses PIK_TOKEN, auth.json from `pik login`, PIK_USERNAME/PIK_PASSWORD, or interactive MCP elicitation when supported.",
		Annotations: readOnlyAnnotations("Get authenticated PIK account"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, domain.UserProfile, error) {
		ag, ok := port.AsAuthGateway(gateway)
		if !ok {
			return nil, domain.UserProfile{}, fmt.Errorf("gateway does not support authentication")
		}
		return runWithAuth(ctx, gateway, req, ag.Me)
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_my_listings",
		Title:       "List authenticated seller listings",
		Description: "List your own PIK inventory across any state: 'active' (default), 'finished', 'inactive', 'expired', or 'hidden'. Supports paging, fields projection, and compact/full shaping.",
		Annotations: readOnlyAnnotations("List authenticated seller listings"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in myListingsArgs) (*mcpsdk.CallToolResult, any, error) {
		ag, ok := port.AsAccountGateway(gateway)
		if !ok {
			return nil, nil, fmt.Errorf("gateway does not support authenticated account listings")
		}
		state, err := domain.ParseListingState(in.State)
		if err != nil {
			return nil, nil, err
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (any, error) {
			doc, err := fetchPagedListings(c, gateway, in.Page, in.AllPages, in.MaxPages, func(p int) (domain.SearchResult, error) {
				return ag.MyListings(c, state, p)
			}, domain.FilterReport{Name: "state", Value: string(state), Kind: "enum", Source: domain.FilterServer, Applied: true})
			if err != nil {
				return nil, err
			}
			return domain.ShapeSearchDocument(doc, domain.SplitFieldsSlice(in.Fields), isCompact(in.Compact, in.Full))
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_listing_limits",
		Title:       "Get posting listing limits",
		Description: "Check authenticated PIK per-segment posting quotas (cars, real estate, other) via GET /listing-limits before creating listings.",
		Annotations: readOnlyAnnotations("Get posting listing limits"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, domain.ListingLimits, error) {
		ag, ok := port.AsAccountGateway(gateway)
		if !ok {
			return nil, domain.ListingLimits{}, fmt.Errorf("gateway does not support listing limits")
		}
		return runWithAuth(ctx, gateway, req, ag.ListingLimits)
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_refresh_limits",
		Title:       "Get listing refresh limits",
		Description: "Check authenticated PIK free and paid ad-refresh quotas ({free_limit, free_count, paid_count, listing_count}) via GET /listing/refresh/limits before bumping listings.",
		Annotations: readOnlyAnnotations("Get listing refresh limits"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, domain.RefreshLimits, error) {
		ag, ok := port.AsAccountGateway(gateway)
		if !ok {
			return nil, domain.RefreshLimits{}, fmt.Errorf("gateway does not support refresh limits")
		}
		return runWithAuth(ctx, gateway, req, ag.RefreshLimits)
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_sponsor_price",
		Title:       "Calculate sponsorship price",
		Description: "Dry-run cost breakdown in KM ({search, refresh, locations, extras, total}) for sponsoring a listing with type (0|1|2), days (1|2|3|5|7|14|21|30), refresh_every (0|3|6|8|24), and locations (e.g. ['homepage']). Does not spend credits.",
		Annotations: readOnlyAnnotations("Calculate sponsorship price"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in sponsorPriceArgs) (*mcpsdk.CallToolResult, domain.SponsorPriceBreakdown, error) {
		ag, ok := port.AsAccountGateway(gateway)
		if !ok {
			return nil, domain.SponsorPriceBreakdown{}, fmt.Errorf("gateway does not support sponsorship pricing")
		}
		sReq := domain.SponsorPriceRequest{
			Type:         in.Type,
			Days:         in.Days,
			RefreshEvery: in.RefreshEvery,
			Locations:    in.Locations,
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.SponsorPriceBreakdown, error) {
			return ag.SponsorPrice(c, in.ID, sReq)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "validate_listing_draft",
		Title:       "Validate listing draft (pre-flight)",
		Description: "Pre-flight check for a listing draft before calling create_listing: validates title length (<=65 chars), category brand/model rules, required category attributes, and detects paid categories (listing_fee / base_listing_price) without creating anything.",
		Annotations: readOnlyAnnotations("Validate listing draft (pre-flight)"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in writeListingArgs) (*mcpsdk.CallToolResult, domain.DraftValidationResult, error) {
		raw := domain.ListingWriteInput{
			Title:            in.Title,
			Description:      in.Description,
			ShortDescription: in.ShortDescription,
			Price:            in.Price,
			PriceByAgreement: in.PriceByAgreement,
			ShowPrice:        in.ShowPrice,
			ListingType:      in.ListingType,
			State:            in.State,
			Address:          in.Address,
			Available:        in.Available,
			Quantity:         in.Quantity,
			SkuNumber:        in.SkuNumber,
			Shipping:         in.Shipping,
			FreeDelivery:     in.FreeDelivery,
			Attributes:       append([]domain.ListingAttributeInput{}, in.Attributes...),
			Extra:            in.Extra,
		}
		if in.CategoryID > 0 {
			v := in.CategoryID
			raw.CategoryID = &v
		}
		if in.BrandID > 0 {
			v := in.BrandID
			raw.BrandID = &v
		}
		if in.ModelID > 0 {
			v := in.ModelID
			raw.ModelID = &v
		}
		if in.CityID > 0 {
			v := in.CityID
			raw.CityID = &v
		}
		if in.CantonID > 0 {
			v := in.CantonID
			raw.CantonID = &v
		}
		if in.CountryID > 0 {
			v := in.CountryID
			raw.CountryID = &v
		}
		res, err := service.ValidateListingDraft(ctx, gateway, raw, in.Attrs)
		if err != nil {
			return nil, domain.DraftValidationResult{}, formatToolError(err)
		}
		return nil, res, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_account_overview",
		Title:       "Get aggregated seller account overview & alerts",
		Description: "Single-call compact seller dashboard combining GET /me (credits, shop package), inventory counts across all 5 states (active/finished/inactive/expired/hidden), refresh quota utilization, per-segment posting limits, and actionable alerts.",
		Annotations: readOnlyAnnotations("Get aggregated seller account overview & alerts"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, domain.AccountOverview, error) {
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.AccountOverview, error) {
			return service.BuildAccountOverview(c, gateway, nil)
		})
	})
}

type writeAuditMeta struct {
	listingID   int
	dryRunTotal *float64
	outcome     string
	target      string
	count       *int
}

func runWriteTool[T any](
	ctx context.Context,
	gateway port.PikGateway,
	req *mcpsdk.CallToolRequest,
	toolName string,
	initialListingID int,
	precheck func(*writeAuditMeta) error,
	fn func(context.Context, *writeAuditMeta) (T, error),
) (*mcpsdk.CallToolResult, T, error) {
	var zero T
	userID := userIDFromRequest(ctx, req)
	clientID := clientIDFromRequest(ctx, req)
	meta := &writeAuditMeta{listingID: initialListingID}

	if err := checkWriteScope(ctx, req, toolName); err != nil {
		recordAudit(AuditEntry{
			Tool:      toolName,
			ListingID: meta.listingID,
			UserID:    userID,
			ClientID:  clientID,
			Outcome:   "denied_scope",
			Error:     err.Error(),
		})
		return nil, zero, err
	}

	if precheck != nil {
		if err := precheck(meta); err != nil {
			outcome := meta.outcome
			if outcome == "" {
				outcome = "error"
			}
			recordAudit(AuditEntry{
				Tool:        toolName,
				ListingID:   meta.listingID,
				UserID:      userID,
				ClientID:    clientID,
				Outcome:     outcome,
				DryRunTotal: meta.dryRunTotal,
				Target:      meta.target,
				Count:       meta.count,
				Error:       err.Error(),
			})
			return nil, zero, err
		}
	}

	elicitRes, res, err := runWithAuth(ctx, gateway, req, func(c context.Context) (T, error) {
		return fn(c, meta)
	})
	if elicitRes != nil {
		recordAudit(AuditEntry{
			Tool:        toolName,
			ListingID:   meta.listingID,
			UserID:      userID,
			ClientID:    clientID,
			Outcome:     "elicitation_required",
			DryRunTotal: meta.dryRunTotal,
			Target:      meta.target,
			Count:       meta.count,
		})
		return elicitRes, zero, nil
	}
	if err != nil {
		outcome := meta.outcome
		if outcome == "" {
			outcome = "error"
		}
		recordAudit(AuditEntry{
			Tool:        toolName,
			ListingID:   meta.listingID,
			UserID:      userID,
			ClientID:    clientID,
			Outcome:     outcome,
			DryRunTotal: meta.dryRunTotal,
			Target:      meta.target,
			Count:       meta.count,
			Error:       err.Error(),
		})
		return nil, zero, err
	}

	outcome := meta.outcome
	if outcome == "" {
		outcome = "success"
	}
	recordAudit(AuditEntry{
		Tool:        toolName,
		ListingID:   meta.listingID,
		UserID:      userID,
		ClientID:    clientID,
		Outcome:     outcome,
		DryRunTotal: meta.dryRunTotal,
		Target:      meta.target,
		Count:       meta.count,
	})
	return nil, res, nil
}

func checkPaidCategory(ctx context.Context, gateway port.PikGateway, categoryID int, confirm bool, toolName string, meta *writeAuditMeta) error {
	if confirm || categoryID <= 0 {
		return nil
	}
	dg, ok := gateway.(port.PikDiscoveryGateway)
	if !ok {
		return nil
	}
	cat, err := dg.Category(ctx, categoryID)
	if err != nil {
		return nil
	}
	fee := cat.ListingFee
	if cat.BaseListingPrice > fee {
		fee = cat.BaseListingPrice
	}
	if fee <= 0 {
		return nil
	}
	meta.dryRunTotal = &fee
	meta.outcome = "confirm_required"
	return fmt.Errorf(
		"%s targets paid category %q (id=%d, listing_fee=%.2f, base_listing_price=%.2f KM) which may spend real PIK credits. Confirm with the user and re-call with confirm=true",
		toolName, cat.Name, cat.ID, cat.ListingFee, cat.BaseListingPrice,
	)
}

func registerSellerWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "create_listing",
		Title:       "Create PIK draft listing",
		Description: "Create a new PIK listing in DRAFT status. Accepts validated category attributes via attributes=[{id, value}] or attrs=['CODE:VALUE']. Paid categories (listing_fee > 0) require confirm=true. Call validate_listing_draft first to check required attributes and fees.",
		Annotations: writeOnceAnnotations("Create PIK draft listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in writeListingArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "create_listing", 0, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support listing creation")
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			if err := checkPaidCategory(c, gateway, in.CategoryID, in.Confirm, "create_listing", meta); err != nil {
				return domain.ListingMutationResult{}, err
			}
			payload, err := in.toDomain(c, gateway)
			if err != nil {
				return domain.ListingMutationResult{}, err
			}
			res, err := wg.CreateListing(c, payload)
			if err == nil && res.ID > 0 {
				meta.listingID = res.ID
			}
			return res, err
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "update_listing",
		Title: "Update PIK listing",
		Description: "Update an existing PIK listing via PUT /listings/:id. " +
			"IMPORTANT: On PIK, the first PUT /listings/:id on a DRAFT listing automatically publishes it to active (same as publish_listing). Switching to a paid category requires confirm=true.",
		Annotations: writeIdempotentAnnotations("Update PIK listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in writeListingArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "update_listing", in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support listing updates")
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			if in.CategoryID > 0 {
				if err := checkPaidCategory(c, gateway, in.CategoryID, in.Confirm, "update_listing", meta); err != nil {
					return domain.ListingMutationResult{}, err
				}
			}
			payload, err := in.toDomain(c, gateway)
			if err != nil {
				return domain.ListingMutationResult{}, err
			}
			return wg.UpdateListing(c, in.ID, payload)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "publish_listing",
		Title:       "Publish DRAFT listing",
		Description: "Publish a DRAFT listing to active status via POST /listings/:id/publish. Paid categories (listing_fee > 0) require confirm=true.",
		Annotations: writeIdempotentAnnotations("Publish DRAFT listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in publishListingArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "publish_listing", in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support publish_listing")
			}
			if in.ID <= 0 {
				return fmt.Errorf("id must be positive")
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			if !in.Confirm {
				if det, err := gateway.Listing(c, in.ID); err == nil && det.CategoryID > 0 {
					if feeErr := checkPaidCategory(c, gateway, det.CategoryID, false, "publish_listing", meta); feeErr != nil {
						return domain.ListingMutationResult{}, feeErr
					}
				}
			}
			return wg.PublishListing(c, in.ID)
		})
	})

	registerSimpleListingMutation(server, gateway, "finish_listing", "Finish/mark listing sold",
		"Mark an active listing as sold/finished via POST /listings/:id/finish.",
		writeIdempotentAnnotations("Finish/mark listing sold"),
		func(wg port.PikWriteGateway, ctx context.Context, id int) (domain.ListingMutationResult, error) {
			return wg.FinishListing(ctx, id)
		})

	registerSimpleListingMutation(server, gateway, "hide_listing", "Hide active listing",
		"Temporarily hide an active listing via POST /listings/:id/hide.",
		writeIdempotentAnnotations("Hide active listing"),
		func(wg port.PikWriteGateway, ctx context.Context, id int) (domain.ListingMutationResult, error) {
			return wg.HideListing(ctx, id)
		})

	registerSimpleListingMutation(server, gateway, "unhide_listing", "Unhide listing",
		"Restore a hidden listing via POST /listings/:id/unhide.",
		writeIdempotentAnnotations("Unhide listing"),
		func(wg port.PikWriteGateway, ctx context.Context, id int) (domain.ListingMutationResult, error) {
			return wg.UnhideListing(ctx, id)
		})

	registerSimpleListingMutation(server, gateway, "refresh_listing", "Refresh/bump listing",
		"Bump a listing to the top of search results via PUT /listings/:id/refresh. Paid once the free quota from get_refresh_limits is exhausted.",
		writeOnceAnnotations("Refresh/bump listing"),
		func(wg port.PikWriteGateway, ctx context.Context, id int) (domain.ListingMutationResult, error) {
			return wg.RefreshListing(ctx, id)
		})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "delete_listing",
		Title:       "Delete listing permanently",
		Description: "Permanently and irreversibly delete a PIK listing via DELETE /listings/:id. Requires confirm=true.",
		Annotations: destructiveAnnotations("Delete listing permanently"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in confirmListingIDArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "delete_listing", in.ID, func(meta *writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support listing deletion")
			}
			if in.ID <= 0 {
				return fmt.Errorf("id must be positive")
			}
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return fmt.Errorf("delete_listing is irreversible; re-call with confirm=true to delete listing %d", in.ID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return wg.DeleteListing(c, in.ID)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "upload_listing_images",
		Title:       "Upload listing images",
		Description: "Upload one or more local image files or http(s):// image URLs to a listing (multipart images[], max 15 MB per image; jpeg/png/webp/avif/heic).",
		Annotations: writeOnceAnnotations("Upload listing images"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in uploadImagesArgs) (*mcpsdk.CallToolResult, domain.ImageUploadResult, error) {
		return runWriteTool(ctx, gateway, req, "upload_listing_images", in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support image uploads")
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ImageUploadResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return wg.UploadListingImages(c, in.ID, in.Sources)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "delete_listing_image",
		Title:       "Delete listing image",
		Description: "Remove an image from a listing by image_id via POST /listings/:id/image-delete. Requires confirm=true.",
		Annotations: destructiveAnnotations("Delete listing image"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in deleteImageArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "delete_listing_image", in.ID, func(meta *writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support image deletion")
			}
			if in.ID <= 0 || strings.TrimSpace(in.ImageID) == "" {
				return fmt.Errorf("positive listing id and image_id are required")
			}
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return fmt.Errorf("delete_listing_image is destructive; re-call with confirm=true to delete image %q from listing %d", in.ImageID, in.ID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return wg.DeleteListingImage(c, in.ID, in.ImageID)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "set_main_listing_image",
		Title:       "Set main cover image",
		Description: "Promote image_id to the listing's cover image via POST /listings/:id/image-main.",
		Annotations: writeIdempotentAnnotations("Set main cover image"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in mainImageArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, "set_main_listing_image", in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support setting main image")
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return wg.SetMainListingImage(c, in.ID, in.ImageID)
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "sponsor_listing",
		Title:       "Sponsor listing (spends credits)",
		Description: "Sponsor a listing via POST /listings/:id/sponsore (SPENDS REAL PIK CREDITS). Always checks live price via get_sponsor_price first and requires confirm=true (and optional expected_total guard).",
		Annotations: destructiveAnnotations("Sponsor listing (spends credits)"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in sponsorListingArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		sReq := domain.SponsorPriceRequest{
			Type:         in.Type,
			Days:         in.Days,
			RefreshEvery: in.RefreshEvery,
			Locations:    in.Locations,
		}
		return runWriteTool(ctx, gateway, req, "sponsor_listing", in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support sponsoring listings")
			}
			if _, hasAcct := port.AsAccountGateway(gateway); !hasAcct {
				return fmt.Errorf("gateway does not support mandatory sponsorship price check")
			}
			return sReq.Validate()
		}, func(c context.Context, meta *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			ag, _ := port.AsAccountGateway(gateway)
			price, err := ag.SponsorPrice(c, in.ID, sReq)
			if err != nil {
				return domain.ListingMutationResult{}, fmt.Errorf("sponsorship price check failed: %w", err)
			}
			total := price.Total
			meta.dryRunTotal = &total
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return domain.ListingMutationResult{}, fmt.Errorf(
					"sponsor_listing spends %.2f KM of real PIK credits (search=%.2f, refresh=%.2f, locations=%.2f, extras=%.2f). Confirm with the user and re-call with confirm=true and expected_total=%.2f",
					price.Total, price.Search, price.Refresh, price.Locations, price.Extras, price.Total,
				)
			}
			if in.ExpectedTotal != nil && *in.ExpectedTotal != price.Total {
				meta.outcome = "aborted"
				return domain.ListingMutationResult{}, fmt.Errorf(
					"sponsorship price %.2f KM does not match expected_total %.2f KM; aborting without spending credits",
					price.Total, *in.ExpectedTotal,
				)
			}
			res, err := wg.SponsorListing(c, in.ID, sReq)
			if err != nil {
				return domain.ListingMutationResult{}, err
			}
			if res.Message == "" {
				res.Message = fmt.Sprintf("sponsored listing %d for %.2f KM", in.ID, price.Total)
			}
			return res, nil
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "set_discount",
		Title:       "Set listing discount price (spends credits)",
		Description: "Set a discounted price in KM for 3, 7, or 30 days via POST /listings/:id/discount (SPENDS REAL PIK CREDITS). Note: price is the new final discounted price in KM, not the discount delta. Requires confirm=true.",
		Annotations: destructiveAnnotations("Set listing discount price (spends credits)"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in discountArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		dReq := domain.DiscountRequest{Price: in.Price, Days: in.Days}
		return runWriteTool(ctx, gateway, req, "set_discount", in.ID, func(meta *writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support discounts")
			}
			if in.ID <= 0 {
				return fmt.Errorf("id must be positive")
			}
			if err := dReq.Validate(); err != nil {
				return err
			}
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return fmt.Errorf(
					"set_discount is a paid promotional option on PIK (spends real credits) and sets listing %d to %.2f KM for %d days. Confirm with the user and re-call with confirm=true",
					in.ID, in.Price, in.Days,
				)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return wg.SetDiscount(c, in.ID, dReq)
		})
	})

	registerSimpleListingMutation(server, gateway, "finish_discount", "End listing discount early",
		"End an active listing discount early and restore the original price via POST /listings/:id/discount/finish.",
		writeIdempotentAnnotations("End listing discount early"),
		func(wg port.PikWriteGateway, ctx context.Context, id int) (domain.ListingMutationResult, error) {
			return wg.FinishDiscount(ctx, id)
		})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "refresh_listings_bulk",
		Title:       "Bulk refresh active listings",
		Description: "Bump multiple eligible active listings oldest-bumped first, strictly capping at remaining free refresh quota by default (free_only=true). Defaults to dry-run (confirm=false); set confirm=true to execute refreshes.",
		Annotations: writeOnceAnnotations("Bulk refresh active listings"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in bulkRefreshArgs) (*mcpsdk.CallToolResult, service.BulkSummary, error) {
		freeOnly := true
		if in.FreeOnly != nil {
			freeOnly = *in.FreeOnly
		}
		var minAge time.Duration
		if in.MinAgeHours > 0 {
			minAge = time.Duration(in.MinAgeHours) * time.Hour
		}
		return runWriteTool(ctx, gateway, req, "refresh_listings_bulk", 0, func(*writeAuditMeta) error {
			if _, ok := port.AsAccountGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support seller account queries")
			}
			if in.Confirm {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.BulkSummary, error) {
			if !in.Confirm {
				meta.outcome = "dry_run"
			}
			pr := newProgressReporter(req)
			return service.BulkRefresh(c, gateway, service.BulkRefreshOptions{
				FreeOnly:      freeOnly,
				CategoryID:    in.CategoryID,
				TitleContains: in.TitleContains,
				MinAge:        minAge,
				Limit:         in.Limit,
				DryRun:        !in.Confirm,
				StopOnError:   in.StopOnError,
				OnProgress:    bulkProgressCallback(c, pr, "refresh"),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "update_prices_bulk",
		Title:       "Bulk update listing prices",
		Description: "Adjust prices across multiple listings by percentage (mode='percent'), fixed KM delta (mode='fixed'), or exact price (mode='set'). Filter by ids, category_id, or title_contains. Defaults to dry-run preview (confirm=false); set confirm=true to apply.",
		Annotations: writeIdempotentAnnotations("Bulk update listing prices"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in bulkPriceArgs) (*mcpsdk.CallToolResult, service.BulkSummary, error) {
		return runWriteTool(ctx, gateway, req, "update_prices_bulk", 0, func(*writeAuditMeta) error {
			if in.Confirm {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.BulkSummary, error) {
			if !in.Confirm {
				meta.outcome = "dry_run"
			}
			pr := newProgressReporter(req)
			return service.BulkPriceUpdate(c, gateway, service.BulkPriceOptions{
				IDs:           in.IDs,
				CategoryID:    in.CategoryID,
				TitleContains: in.TitleContains,
				Mode:          in.Mode,
				Amount:        in.Amount,
				Limit:         in.Limit,
				DryRun:        !in.Confirm,
				StopOnError:   in.StopOnError,
				OnProgress:    bulkProgressCallback(c, pr, "price_update"),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "auto_refresh_listings",
		Title:       "Quota-aware auto-refresh listings",
		Description: "Run a single quota-aware auto-refresh pass (same selection, pacing, and state tracking as `pik listings auto-refresh`). Bumps the stalest eligible active listings oldest-bumped first, strictly bounded by free_remaining - reserve_free (never spends paid PIK credits). Defaults to dry_run=true; set dry_run=false to execute refreshes.",
		Annotations: writeOnceAnnotations("Quota-aware auto-refresh listings"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in autoRefreshArgs) (*mcpsdk.CallToolResult, service.AutoRefreshRunResult, error) {
		dryRun := true
		if in.DryRun != nil {
			dryRun = *in.DryRun
		}
		var (
			minAge      = service.DefaultAutoRefreshMinAge
			windowStart string
			windowEnd   string
		)
		return runWriteTool(ctx, gateway, req, "auto_refresh_listings", 0, func(*writeAuditMeta) error {
			if _, ok := port.AsAccountGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support seller account queries")
			}
			if !dryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
			}
			if in.ReserveFree < 0 {
				return fmt.Errorf("reserve_free cannot be negative")
			}
			if in.MaxRefreshes < 0 {
				return fmt.Errorf("max_refreshes cannot be negative")
			}
			if strings.TrimSpace(in.MinAge) != "" {
				d, err := domain.ParseAgeDuration(in.MinAge)
				if err != nil {
					return fmt.Errorf("invalid min_age %q: %w", in.MinAge, err)
				}
				if d < 0 {
					return fmt.Errorf("min_age cannot be negative")
				}
				minAge = d
			}
			if strings.TrimSpace(in.Window) != "" {
				var err error
				windowStart, windowEnd, err = service.ParseTimeWindow(in.Window)
				if err != nil {
					return err
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.AutoRefreshRunResult, error) {
			if dryRun {
				meta.outcome = "dry_run"
			}
			profile, statePath, err := resolveAutoRefreshTarget(c, gateway, req)
			if err != nil {
				return service.AutoRefreshRunResult{}, err
			}
			pr := newProgressReporter(req)
			svc := service.NewAutoRefreshService(gateway)
			return svc.RunOnce(c, service.AutoRefreshConfig{
				Profile:     profile,
				StatePath:   statePath,
				MinAge:      minAge,
				MaxPerRun:   in.MaxRefreshes,
				ReserveFree: in.ReserveFree,
				CategoryIDs: in.CategoryIDs,
				IncludeIDs:  in.IncludeIDs,
				ExcludeIDs:  in.ExcludeIDs,
				WindowStart: windowStart,
				WindowEnd:   windowEnd,
				DryRun:      dryRun,
				OnProgress:  autoRefreshProgressCallback(c, pr),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "sync_listings_catalog",
		Title: "Sync seller catalog by SKU",
		Description: "Reconcile a catalog of structured items (or local CSV/JSON/JSONL file in stdio mode) against your active and inactive PIK listings matched by SKU (same engine as `pik listings sync`). " +
			"Defaults to dry_run=true to preview create/update/finish/skip diffs without mutating PIK. Applying mutations requires dry_run=false and confirm=true (especially for finishes, draft auto-publishes, or paid-category creates/publishes).",
		Annotations: writeOnceAnnotations("Sync seller catalog by SKU"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in syncCatalogArgs) (*mcpsdk.CallToolResult, service.BulkSummary, error) {
		dryRun := true
		if in.DryRun != nil {
			dryRun = *in.DryRun
		}
		var rows []service.CatalogRow
		return runWriteTool(ctx, gateway, req, "sync_listings_catalog", 0, func(*writeAuditMeta) error {
			if _, ok := port.AsAccountGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support seller account queries")
			}
			if !dryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
			}
			hasItems := len(in.Items) > 0
			filePath := strings.TrimSpace(in.File)
			hasFile := filePath != ""
			if hasItems && hasFile {
				return fmt.Errorf("provide either items or file, not both")
			}
			if !hasItems && !hasFile {
				return fmt.Errorf("items (non-empty array) or file path is required")
			}
			if hasFile {
				var extra *mcpsdk.RequestExtra
				if req != nil {
					extra = req.Extra
				}
				if watchOwnerForContext(ctx, extra) != ownerUserID {
					return fmt.Errorf("file parameter is only supported in local/stdio mode; pass structured items directly")
				}
				parsed, err := service.ParseCatalogFile(filePath)
				if err != nil {
					return err
				}
				if len(parsed) == 0 {
					return fmt.Errorf("catalog file %s contains no rows", filePath)
				}
				rows = parsed
			} else {
				rows = in.Items
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.BulkSummary, error) {
			if !dryRun && !in.Confirm {
				seenCat := map[int]bool{}
				for _, row := range rows {
					if row.CategoryID == nil || *row.CategoryID <= 0 || seenCat[*row.CategoryID] {
						continue
					}
					seenCat[*row.CategoryID] = true
					if err := checkPaidCategory(c, gateway, *row.CategoryID, false, "sync_listings_catalog", meta); err != nil {
						return service.BulkSummary{}, err
					}
				}
				meta.outcome = "confirm_required"
				if in.FinishMissing {
					return service.BulkSummary{}, fmt.Errorf("sync_listings_catalog with dry_run=false and finish_missing=true will mutate and finish live PIK listings; preview with dry_run=true first, then re-call with dry_run=false and confirm=true")
				}
				return service.BulkSummary{}, fmt.Errorf("sync_listings_catalog with dry_run=false mutates live PIK listings; preview with dry_run=true first, then re-call with dry_run=false and confirm=true")
			}
			if dryRun {
				meta.outcome = "dry_run"
			}
			pr := newProgressReporter(req)
			return service.SyncCatalog(c, gateway, service.SyncCatalogOptions{
				Rows:          rows,
				Publish:       in.Publish,
				AllowPublish:  in.AllowPublish,
				FinishMissing: in.FinishMissing,
				DryRun:        dryRun,
				StopOnError:   in.StopOnError,
				OnProgress:    bulkProgressCallback(c, pr, "catalog_sync"),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "bulk_lifecycle_listings",
		Title: "Bulk listing lifecycle actions (hide/unhide/finish/delete)",
		Description: "Apply a lifecycle action ('hide', 'unhide', 'finish', or 'delete') across multiple listing IDs (same engine as `pik listings hide|unhide|finish|delete`). " +
			"Defaults to dry_run=true to preview the per-item plan without mutating PIK. Executing action='delete' requires both dry_run=false and confirm=true.",
		Annotations: destructiveAnnotations("Bulk listing lifecycle actions (hide/unhide/finish/delete)"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in bulkLifecycleArgs) (*mcpsdk.CallToolResult, service.BulkSummary, error) {
		dryRun := true
		if in.DryRun != nil {
			dryRun = *in.DryRun
		}
		action := strings.ToLower(strings.TrimSpace(in.Action))
		return runWriteTool(ctx, gateway, req, "bulk_lifecycle_listings", 0, func(meta *writeAuditMeta) error {
			switch action {
			case "hide", "unhide", "finish", "delete":
			default:
				return fmt.Errorf("invalid action %q (expected hide, unhide, finish, or delete)", in.Action)
			}
			if !hasPositiveID(in.IDs) {
				return fmt.Errorf("ids must contain at least one positive listing ID")
			}
			if !dryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
				if action == "delete" && !in.Confirm {
					meta.outcome = "confirm_required"
					return fmt.Errorf("bulk_lifecycle_listings with action='delete' is irreversible; preview with dry_run=true first, then re-call with dry_run=false and confirm=true")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.BulkSummary, error) {
			if dryRun {
				meta.outcome = "dry_run"
			}
			pr := newProgressReporter(req)
			return service.BulkLifecycle(c, gateway, service.BulkLifecycleOptions{
				Action:      action,
				ListingIDs:  in.IDs,
				DryRun:      dryRun,
				StopOnError: in.StopOnError,
				OnProgress:  bulkProgressCallback(c, pr, action),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "set_discounts_bulk",
		Title: "Bulk set listing discounts (spends credits)",
		Description: "Apply a percentage-based (percent) or fixed-price (price in KM) promotional discount for 3, 7, or 30 days across multiple listing IDs (SPENDS REAL PIK CREDITS; same engine as `pik listings discount set`). " +
			"Defaults to dry_run=true to preview per-item discounted prices without spending credits. Executing requires both dry_run=false and confirm=true.",
		Annotations: destructiveAnnotations("Bulk set listing discounts (spends credits)"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in bulkDiscountArgs) (*mcpsdk.CallToolResult, service.BulkSummary, error) {
		dryRun := true
		if in.DryRun != nil {
			dryRun = *in.DryRun
		}
		return runWriteTool(ctx, gateway, req, "set_discounts_bulk", 0, func(meta *writeAuditMeta) error {
			if !hasPositiveID(in.IDs) {
				return fmt.Errorf("ids must contain at least one positive listing ID")
			}
			if in.Days != 3 && in.Days != 7 && in.Days != 30 {
				return fmt.Errorf("invalid discount days %d (expected 3, 7, or 30)", in.Days)
			}
			if in.Percent == nil && in.Price == nil {
				return fmt.Errorf("either percent or price is required")
			}
			if in.Percent != nil && in.Price != nil {
				return fmt.Errorf("pass either percent or price, not both")
			}
			if in.Percent != nil && (*in.Percent <= 0 || *in.Percent >= 100) {
				return fmt.Errorf("discount percent must be between 0 and 100 (exclusive), got %.2f", *in.Percent)
			}
			if in.Price != nil && *in.Price <= 0 {
				return fmt.Errorf("discount price must be greater than 0, got %.2f", *in.Price)
			}
			if !dryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing discounts")
				}
				if !in.Confirm {
					meta.outcome = "confirm_required"
					return fmt.Errorf("set_discounts_bulk is a paid promotional option on PIK (spends real credits); preview with dry_run=true first, then re-call with dry_run=false and confirm=true")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.BulkSummary, error) {
			if dryRun {
				meta.outcome = "dry_run"
			}
			pr := newProgressReporter(req)
			return service.BulkDiscount(c, gateway, service.BulkDiscountOptions{
				ListingIDs:  in.IDs,
				Percent:     in.Percent,
				FixedPrice:  in.Price,
				Days:        in.Days,
				DryRun:      dryRun,
				StopOnError: in.StopOnError,
				OnProgress:  bulkProgressCallback(c, pr, "discount_set"),
			})
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "clone_listing",
		Title: "Clone listing into new draft",
		Description: "Duplicate an existing PIK listing into a new draft (optionally overriding title, price, description, state, SKU, or attributes, copying source images via copy_images=true, and publishing via publish=true). " +
			"Set dry_run=true to preview the mapped ListingWriteInput and estimated category fee without mutating PIK. " +
			"Requires confirm=true when publishing (publish=true) or targeting a paid category (listing_fee > 0).",
		Annotations: writeOnceAnnotations("Clone listing into new draft"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in cloneListingArgs) (*mcpsdk.CallToolResult, service.CloneListingResult, error) {
		return runWriteTool(ctx, gateway, req, "clone_listing", in.SourceID, func(*writeAuditMeta) error {
			if in.SourceID <= 0 {
				return fmt.Errorf("source_id must be positive")
			}
			if !in.DryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing creation")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.CloneListingResult, error) {
			plan, err := service.PlanCloneListing(c, gateway, in.SourceID, service.CloneListingOptions{
				Title:            in.Title,
				Description:      in.Description,
				ShortDescription: in.ShortDescription,
				Price:            in.Price,
				PriceByAgreement: in.PriceByAgreement,
				ShowPrice:        in.ShowPrice,
				ListingType:      in.ListingType,
				State:            in.State,
				SkuNumber:        in.SkuNumber,
				Attributes:       in.Attributes,
				AttrSpecs:        in.Attrs,
				CopyImages:       in.CopyImages,
				Publish:          in.Publish,
				DryRun:           true,
			})
			if err != nil {
				return service.CloneListingResult{}, err
			}
			if plan.Fee.IsPaid {
				fee := plan.Fee.EstimatedFee
				meta.dryRunTotal = &fee
			}
			if in.DryRun {
				meta.outcome = "dry_run"
				return plan, nil
			}
			if plan.Fee.IsPaid && !in.Confirm {
				meta.outcome = "confirm_required"
				return service.CloneListingResult{}, fmt.Errorf(
					"clone_listing targets paid category %q (id=%d, listing_fee=%.2f, base_listing_price=%.2f KM) which may spend real PIK credits. Preview with dry_run=true, confirm with the user, and re-call with confirm=true",
					plan.CategoryName, plan.CategoryID, plan.Fee.ListingFee, plan.Fee.BaseListingPrice,
				)
			}
			if in.Publish && !in.Confirm {
				meta.outcome = "confirm_required"
				return service.CloneListingResult{}, fmt.Errorf(
					"clone_listing with publish=true publishes a live listing on PIK; preview with dry_run=true first, then re-call with publish=true and confirm=true",
				)
			}
			res, err := service.ExecuteCloneListing(c, gateway, plan)
			if res.NewID > 0 {
				meta.listingID = res.NewID
			}
			return res, err
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "relist_listing",
		Title: "One-step relist expired/finished listing",
		Description: "Relist an expired, finished, inactive, or hidden PIK listing in one step: unhides hidden listings, publishes drafts, or clones-and-publishes expired/finished listings (copying images by default). " +
			"Set dry_run=true to preview the relist strategy, mapped ListingWriteInput, and estimated category fee without mutating PIK. " +
			"Requires confirm=true when publishing or targeting a paid category (listing_fee > 0).",
		Annotations: writeOnceAnnotations("One-step relist expired/finished listing"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in relistListingArgs) (*mcpsdk.CallToolResult, service.RelistListingResult, error) {
		return runWriteTool(ctx, gateway, req, "relist_listing", in.ID, func(*writeAuditMeta) error {
			if in.ID <= 0 {
				return fmt.Errorf("id must be positive")
			}
			if !in.DryRun {
				if _, ok := port.AsWriteGateway(gateway); !ok {
					return fmt.Errorf("gateway does not support listing mutations")
				}
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (service.RelistListingResult, error) {
			plan, err := service.PlanRelistListing(c, gateway, in.ID, service.RelistListingOptions{
				Title:      in.Title,
				Price:      in.Price,
				Attributes: in.Attributes,
				AttrSpecs:  in.Attrs,
				CopyImages: in.CopyImages,
				DryRun:     true,
			})
			if err != nil {
				return service.RelistListingResult{}, err
			}
			if plan.Fee.IsPaid && plan.Strategy != service.RelistStrategyUnhide {
				fee := plan.Fee.EstimatedFee
				meta.dryRunTotal = &fee
			}
			if in.DryRun {
				meta.outcome = "dry_run"
				return plan, nil
			}
			if plan.Fee.IsPaid && plan.Strategy != service.RelistStrategyUnhide && !in.Confirm {
				meta.outcome = "confirm_required"
				return service.RelistListingResult{}, fmt.Errorf(
					"relist_listing (%s) targets paid category %q (id=%d, listing_fee=%.2f, base_listing_price=%.2f KM) which may spend real PIK credits. Preview with dry_run=true, confirm with the user, and re-call with confirm=true",
					plan.Strategy, plan.CategoryName, plan.CategoryID, plan.Fee.ListingFee, plan.Fee.BaseListingPrice,
				)
			}
			if plan.WillPublish && !in.Confirm {
				meta.outcome = "confirm_required"
				return service.RelistListingResult{}, fmt.Errorf(
					"relist_listing will publish listing %d (strategy=%s); preview with dry_run=true first, then re-call with confirm=true",
					in.ID, plan.Strategy,
				)
			}
			res, err := service.ExecuteRelistListing(c, gateway, plan)
			if res.ListingID > 0 {
				meta.listingID = res.ListingID
			}
			return res, err
		})
	})
}

func hasPositiveID(ids []int) bool {
	for _, id := range ids {
		if id > 0 {
			return true
		}
	}
	return false
}

func resolveAutoRefreshTarget(ctx context.Context, gateway port.PikGateway, req *mcpsdk.CallToolRequest) (profile, statePath string, err error) {
	var extra *mcpsdk.RequestExtra
	if req != nil {
		extra = req.Extra
	}
	if uid := watchOwnerForContext(ctx, extra); uid != ownerUserID {
		path, pathErr := userAutoRefreshStatePath(uid)
		if pathErr != nil {
			return "", "", pathErr
		}
		return "default", path, nil
	}
	if ag, ok := port.AsAuthGateway(gateway); ok {
		if st, err := ag.AuthStatus(ctx, false); err == nil && strings.TrimSpace(st.ActiveProfile) != "" {
			return st.ActiveProfile, "", nil
		}
	}
	return strings.TrimSpace(os.Getenv("PIK_PROFILE")), "", nil
}

func registerSimpleListingMutation(
	server *mcpsdk.Server,
	gateway port.PikGateway,
	name, title, desc string,
	ann *mcpsdk.ToolAnnotations,
	fn func(port.PikWriteGateway, context.Context, int) (domain.ListingMutationResult, error),
) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        name,
		Title:       title,
		Description: desc,
		Annotations: ann,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listingIDArgs) (*mcpsdk.CallToolResult, domain.ListingMutationResult, error) {
		return runWriteTool(ctx, gateway, req, name, in.ID, func(*writeAuditMeta) error {
			if _, ok := port.AsWriteGateway(gateway); !ok {
				return fmt.Errorf("gateway does not support %s", name)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.ListingMutationResult, error) {
			wg, _ := port.AsWriteGateway(gateway)
			return fn(wg, c, in.ID)
		})
	})
}
