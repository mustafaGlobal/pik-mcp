// Package mcp is an inbound adapter exposing the PIK gateway as MCP
// tools over stdio (newline-delimited JSON-RPC), so AI agents can search
// listings and discover filter IDs.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

var (
	mcpDealsTimeBudget          = 18 * time.Second
	mcpDealsMaxPages            = 5
	mcpDealsMaxBenchmarkQueries = 15
)

// searchArgs are the inputs of the search_listings tool. Zero means unset.
type searchArgs struct {
	Keyword           string   `json:"keyword,omitempty" jsonschema:"search keyword, e.g. 'audi a4' (supports 'a | b' or 'a OR b' for OR-merged queries). Optional when category_id/category_ids is set — leave broad or empty in technical categories to avoid missing poorly titled listings"`
	Query             string   `json:"query,omitempty" jsonschema:"alias for keyword (optional when category_id/category_ids is set)"`
	OrKeywords        []string `json:"or_keywords,omitempty" jsonschema:"additional OR search keywords (merged across queries and deduplicated; each entry also supports 'a | b' or 'a OR b')"`
	Category          string   `json:"category,omitempty" jsonschema:"category name (e.g. 'Laptopi', 'Automobili'); automatically resolved to category_id when category_id and category_ids are not set"`
	CategoryID        int      `json:"category_id,omitempty" jsonschema:"category ID from list_categories, suggest_category or find_category"`
	CategoryIDs       []int    `json:"category_ids,omitempty" jsonschema:"multiple category IDs to query and merge (merged with category_id if both are set)"`
	BrandID           int      `json:"brand_id,omitempty" jsonschema:"brand ID from list_brands"`
	BrandIDs          []int    `json:"brand_ids,omitempty" jsonschema:"multiple brand IDs from list_brands (merged with brand_id if both are set)"`
	ModelID           int      `json:"model_id,omitempty" jsonschema:"model ID from list_models"`
	ModelIDs          []int    `json:"model_ids,omitempty" jsonschema:"multiple model IDs from list_models (merged with model_id if both are set; requires a single category)"`
	PriceFrom         int      `json:"price_from,omitempty" jsonschema:"minimum price in KM"`
	PriceTo           int      `json:"price_to,omitempty" jsonschema:"maximum price in KM"`
	BudgetEUR         int      `json:"budget_eur,omitempty" jsonschema:"maximum budget in EUR (converted to KM at fixed 1 EUR = 1.95583 KM and applied as price_to)"`
	Currency          string   `json:"currency,omitempty" jsonschema:"display currency: 'KM' (default) or 'EUR' (fixed 1 EUR = 1.95583 KM; converts price_stats to EUR)"`
	Location          string   `json:"location,omitempty" jsonschema:"city or canton name (e.g. 'Tuzla', 'Sarajevo', 'Banja Luka'); automatically resolved to city_id or canton_id when no explicit city/canton IDs are set"`
	CantonID          int      `json:"canton_id,omitempty" jsonschema:"canton ID from list_locations"`
	CantonIDs         []int    `json:"canton_ids,omitempty" jsonschema:"multiple canton IDs from list_locations (merged with canton_id if both are set)"`
	CityID            int      `json:"city_id,omitempty" jsonschema:"city ID from list_cities"`
	CityIDs           []int    `json:"city_ids,omitempty" jsonschema:"multiple city IDs from list_cities (merged with city_id if both are set)"`
	Near              string   `json:"near,omitempty" jsonschema:"centre for distance filtering/sorting: city name (e.g. 'Sarajevo') or 'lat,lon'"`
	RadiusKM          *float64 `json:"radius_km,omitempty" jsonschema:"radius in km with near (default 50; 0 or sort_by='distance' sorts without radius cutoff)"`
	SellerType        string   `json:"seller_type,omitempty" jsonschema:"seller type filter: 'all' (default), 'shop' (PIK Shop), or 'private'"`
	Attributes        string   `json:"attributes,omitempty" jsonschema:"validated attribute filters, semicolon-separated CODE:VALUE, e.g. 'gorivo:benzin;godiste:2008-2013' (requires category_id)"`
	Attrs             []string `json:"attrs,omitempty" jsonschema:"validated attribute filters as separate CODE:VALUE strings"`
	MinYear           int      `json:"min_year,omitempty" jsonschema:"minimum vehicle year"`
	MaxYear           int      `json:"max_year,omitempty" jsonschema:"maximum vehicle year"`
	MinKM             int      `json:"min_km,omitempty" jsonschema:"minimum vehicle mileage in km"`
	MaxKM             int      `json:"max_km,omitempty" jsonschema:"maximum vehicle mileage in km"`
	MinPower          int      `json:"min_power,omitempty" jsonschema:"minimum vehicle power in kW"`
	MaxPower          int      `json:"max_power,omitempty" jsonschema:"maximum vehicle power in kW"`
	MinHP             int      `json:"min_hp,omitempty" jsonschema:"minimum vehicle power in HP/KS (converted to kW)"`
	MaxHP             int      `json:"max_hp,omitempty" jsonschema:"maximum vehicle power in HP/KS (converted to kW)"`
	Fuel              string   `json:"fuel,omitempty" jsonschema:"vehicle fuel: benzin, dizel, plin, hibrid, mild hibrid, plug in hibrid, elektro (comma-separated for OR)"`
	Transmission      string   `json:"transmission,omitempty" jsonschema:"vehicle transmission: manual or automatic"`
	State             string   `json:"state,omitempty" jsonschema:"item condition: 'new' or 'used'"`
	ListingType       string   `json:"listing_type,omitempty" jsonschema:"listing type: 'sell', 'buy' or 'rent'"`
	SortBy            string   `json:"sort_by,omitempty" jsonschema:"sort field: 'relevance', 'price', 'price_asc', 'price_desc', 'date_desc', 'created_at', 'renewed_at', 'year', 'km', 'distance', 'discount' or 'price_per_m2' (default: PIK relevance)"`
	SortOrder         string   `json:"sort_order,omitempty" jsonschema:"sort direction: 'asc' or 'desc' (only with sort_by)"`
	PerPage           int      `json:"per_page,omitempty" jsonschema:"results per page (default 20, 40 when all_pages=true, max 100)"`
	Page              int      `json:"page,omitempty" jsonschema:"result page, 1-based"`
	AvailableOnly     *bool    `json:"available_only,omitempty" jsonschema:"only available listings (default true; set false to include sold/reserved)"`
	HasPrice          bool     `json:"has_price,omitempty" jsonschema:"require explicit positive price (excludes 'Po dogovoru' / 'Na upit')"`
	OnlyDiscounted    bool     `json:"only_discounted,omitempty" jsonschema:"only keep listings with an active discount"`
	MinDiscount       float64  `json:"min_discount,omitempty" jsonschema:"minimum discount percentage (0-100)"`
	Delivery          bool     `json:"delivery,omitempty" jsonschema:"only listings with delivery/shipping enabled (hydrates details)"`
	MinPhotos         int      `json:"min_photos,omitempty" jsonschema:"minimum number of photos"`
	HasDescription    bool     `json:"has_description,omitempty" jsonschema:"only listings with a non-empty description (hydrates details)"`
	Require           []string `json:"require,omitempty" jsonschema:"require explicitly true equipment attributes, e.g. ['abs','esp','ac'] (hydrates details)"`
	TitleContains     []string `json:"title_contains,omitempty" jsonschema:"require listing title to match all given terms, word:<term>, or /regex/"`
	StrictCity        bool     `json:"strict_city,omitempty" jsonschema:"exclude listings whose title or address names another city"`
	ExcludeNoise      bool     `json:"exclude_noise,omitempty" jsonschema:"exclude replicas, broken, wanted, or reserved listings"`
	ExcludeSponsored  bool     `json:"exclude_sponsored,omitempty" jsonschema:"exclude sponsored/featured listings"`
	ExcludeForeign    bool     `json:"exclude_foreign,omitempty" jsonschema:"exclude foreign-plate / un-customs-cleared vehicles ('stranac')"`
	ExcludeTitle      []string `json:"exclude_title,omitempty" jsonschema:"exclude listings whose title matches any given term, word:<term>, or /regex/ (fast, no detail fetch)"`
	ExcludeKeywords   []string `json:"exclude_keywords,omitempty" jsonschema:"exclude listings whose title or description contains any given term, word:<term>, or /regex/ (hydrates details for description matching)"`
	ExcludeBrand      []string `json:"exclude_brand,omitempty" jsonschema:"exclude brands by ID or name (e.g. ['Smart', 'BMW'])"`
	ExcludeModel      []string `json:"exclude_model,omitempty" jsonschema:"exclude models by ID or name (e.g. ['ForTwo', '3008'])"`
	DescContains      []string `json:"desc_contains,omitempty" jsonschema:"require listing description to contain all given terms (hydrates details)"`
	DescExcludes      []string `json:"desc_excludes,omitempty" jsonschema:"exclude listings whose description contains any given term (hydrates details)"`
	MinRAMGB          int      `json:"min_ram_gb,omitempty" jsonschema:"minimum RAM in GB (derived from title/detail for tech listings)"`
	MaxRAMGB          int      `json:"max_ram_gb,omitempty" jsonschema:"maximum RAM in GB (derived from title/detail for tech listings)"`
	MinSSDGB          int      `json:"min_ssd_gb,omitempty" jsonschema:"minimum SSD capacity in GB (derived from title/detail for tech listings)"`
	CPU               string   `json:"cpu,omitempty" jsonschema:"CPU filter: vendor, tier, or model, e.g. 'i5', 'i7', 'ryzen5', 'ryzen7', 'm1' (comma-separated for OR)"`
	MinCPUGen         int      `json:"min_cpu_gen,omitempty" jsonschema:"minimum CPU generation (e.g. 10 for Intel >= 10th gen or Ryzen >= 4000)"`
	RAMType           string   `json:"ram_type,omitempty" jsonschema:"RAM type filter, e.g. 'ddr4', 'ddr5', 'lpddr5' (comma-separated for OR)"`
	IncludeAttributes bool     `json:"include_attributes,omitempty" jsonschema:"include year/fuel/km/power fields in each ad card (they are part of the stable schema)"`
	IncludeSnippets   bool     `json:"include_snippets,omitempty" jsonschema:"hydrate matched listings (capped at 20) to attach a compact plain-text description_snippet (<=280 chars) without embedding full detail payloads"`
	CreatedSince      string   `json:"created_since,omitempty" jsonschema:"only listings published on/after YYYY-MM-DD or RFC3339 (hydrates details for exact created_at)"`
	RefreshedSince    string   `json:"refreshed_since,omitempty" jsonschema:"only listings refreshed/bumped on/after YYYY-MM-DD or RFC3339"`
	UpdatedSince      string   `json:"updated_since,omitempty" jsonschema:"only listings updated on/after YYYY-MM-DD or RFC3339 (hydrates details)"`
	MaxAgeDays        int      `json:"max_age_days,omitempty" jsonschema:"maximum publication age in days since created_at (hydrates details)"`
	MaxRefreshAgeDays int      `json:"max_refresh_age_days,omitempty" jsonschema:"maximum days since last refresh/bump"`
	VerifyDetails     bool     `json:"verify_details,omitempty" jsonschema:"hydrate live details for matched ads to verify price, active status, created_at, and specs before ranking"`
	Fresh             *bool    `json:"fresh,omitempty" jsonschema:"bypass local HTTP cache for live search/detail fetches (default true)"`
	AllPages          bool     `json:"all_pages,omitempty" jsonschema:"fetch multiple pages (bounded by max_pages)"`
	MaxPages          int      `json:"max_pages,omitempty" jsonschema:"page bound for all_pages (default 10, max 50)"`
	Dedupe            *bool    `json:"dedupe,omitempty" jsonschema:"group duplicate ads around the best row (default true)"`
	DedupeCrossSeller bool     `json:"dedupe_cross_seller,omitempty" jsonschema:"also collapse cross-seller/agency real-estate duplicates matching area and price"`
	Facets            []string `json:"facets,omitempty" jsonschema:"aggregate counts by field, e.g. ['brand','fuel','year'] (allowed: brand, fuel, year, city, seller, state, km, price)"`
	PriceStats        bool     `json:"price_stats,omitempty" jsonschema:"compute price statistics (min, p25, median, p75, mean, max, plus active/sold and private/shop breakdowns) in meta.price_stats"`
	CountOnly         bool     `json:"count_only,omitempty" jsonschema:"return only the filtered result count (plus meta/facets) and omit items"`
	FastCount         bool     `json:"fast_count,omitempty" jsonschema:"return raw server total from page 1 without fetching extra pages (implies count_only; skips client filters)"`
	Fields            []string `json:"fields,omitempty" jsonschema:"optional list of fields to project per item, e.g. ['id','title','price','year','km','city','description_snippet']"`
	Compact           *bool    `json:"compact,omitempty" jsonschema:"omit null/empty fields and image URL arrays (default true; set false or full=true for full schema)"`
	Full              bool     `json:"full,omitempty" jsonschema:"return full uncompacted items including null fields and image URLs"`
}

type dealsArgs struct {
	Keyword           string   `json:"keyword,omitempty" jsonschema:"optional search keyword"`
	CategoryID        int      `json:"category_id,omitempty" jsonschema:"single category ID from list_categories"`
	CategoryIDs       []int    `json:"category_ids,omitempty" jsonschema:"multiple category IDs from list_categories"`
	BrandID           int      `json:"brand_id,omitempty" jsonschema:"brand ID from list_brands"`
	ModelID           int      `json:"model_id,omitempty" jsonschema:"model ID from list_models"`
	PriceFrom         int      `json:"price_from,omitempty" jsonschema:"minimum price in KM"`
	PriceTo           int      `json:"price_to,omitempty" jsonschema:"maximum price in KM"`
	CantonID          int      `json:"canton_id,omitempty" jsonschema:"canton ID from list_locations"`
	CityID            int      `json:"city_id,omitempty" jsonschema:"city ID from list_cities"`
	State             string   `json:"state,omitempty" jsonschema:"item condition: 'new' or 'used'"`
	SellerType        string   `json:"seller_type,omitempty" jsonschema:"'shop' or 'private'"`
	Attrs             []string `json:"attrs,omitempty" jsonschema:"validated attribute filters CODE:VALUE or CODE>=NUM (requires single category)"`
	Fuel              string   `json:"fuel,omitempty" jsonschema:"fuel: benzin, dizel, plin, hibrid, elektro"`
	Transmission      string   `json:"transmission,omitempty" jsonschema:"manual or automatic"`
	MinYear           int      `json:"min_year,omitempty" jsonschema:"minimum year"`
	MaxYear           int      `json:"max_year,omitempty" jsonschema:"maximum year"`
	MinKM             int      `json:"min_km,omitempty" jsonschema:"minimum mileage"`
	MaxKM             int      `json:"max_km,omitempty" jsonschema:"maximum mileage"`
	MinRAMGB          int      `json:"min_ram_gb,omitempty" jsonschema:"minimum RAM in GB (derived from title/detail for tech listings)"`
	MaxRAMGB          int      `json:"max_ram_gb,omitempty" jsonschema:"maximum RAM in GB (derived from title/detail for tech listings)"`
	MinSSDGB          int      `json:"min_ssd_gb,omitempty" jsonschema:"minimum SSD capacity in GB (derived from title/detail for tech listings)"`
	CPU               string   `json:"cpu,omitempty" jsonschema:"CPU filter: vendor, tier, or model, e.g. 'i5', 'i7', 'ryzen5', 'ryzen7', 'm1' (comma-separated for OR)"`
	MinCPUGen         int      `json:"min_cpu_gen,omitempty" jsonschema:"minimum CPU generation (e.g. 10 for Intel >= 10th gen or Ryzen >= 4000)"`
	RAMType           string   `json:"ram_type,omitempty" jsonschema:"RAM type filter, e.g. 'ddr4', 'ddr5', 'lpddr5' (comma-separated for OR)"`
	IncludeSold       bool     `json:"include_sold,omitempty" jsonschema:"include sold/reserved listings"`
	HasPrice          *bool    `json:"has_price,omitempty" jsonschema:"require explicit positive price (default true)"`
	StrictCity        bool     `json:"strict_city,omitempty" jsonschema:"exclude listings whose title or address names another city"`
	ExcludeNoise      *bool    `json:"exclude_noise,omitempty" jsonschema:"exclude wanted/reserved/broken noise (default true)"`
	ExcludeForeign    bool     `json:"exclude_foreign,omitempty" jsonschema:"exclude foreign-plate / un-customs-cleared vehicles ('stranac')"`
	ExcludeTitle      []string `json:"exclude_title,omitempty" jsonschema:"exclude titles matching text, word:<term>, or /regex/"`
	ExcludeBrand      []string `json:"exclude_brand,omitempty" jsonschema:"exclude brands by ID or name (e.g. ['Smart', 'BMW'])"`
	ExcludeModel      []string `json:"exclude_model,omitempty" jsonschema:"exclude models by ID or name (e.g. ['ForTwo', '3008'])"`
	DedupeCrossSeller bool     `json:"dedupe_cross_seller,omitempty" jsonschema:"collapse cross-seller real-estate agency duplicates"`
	PerUnit           string   `json:"per_unit,omitempty" jsonschema:"benchmark metric: 'auto' (KM/m2 on real estate), 'price', or 'm2'"`
	MinDiscount       float64  `json:"min_discount,omitempty" jsonschema:"minimum discount percentage below median (default 15)"`
	MaxCandidates     int      `json:"max_candidates,omitempty" jsonschema:"maximum candidates to inspect (0 = all fetched, default 0)"`
	MaxPages          int      `json:"max_pages,omitempty" jsonschema:"result pages per category to scan (0=auto)"`
	All               bool     `json:"all,omitempty" jsonschema:"scan all available result pages (up to 50 pages / 5,000 ads per category)"`
	Limit             int      `json:"limit,omitempty" jsonschema:"maximum deals to return (default 10; ignored when buckets is set)"`
	Buckets           string   `json:"buckets,omitempty" jsonschema:"budget buckets: count (e.g. '4') or ranges ('0-4500,4501-8000,8001-11500,11501-15000')"`
	PerBucket         int      `json:"per_bucket,omitempty" jsonschema:"maximum deals per budget bucket (default 3)"`
	Details           bool     `json:"details,omitempty" jsonschema:"include hydrated detail objects on returned deals"`
	VerifyDetails     *bool    `json:"verify_details,omitempty" jsonschema:"verify top deal details (city, customs, description traps) after benchmarking (default true)"`
	ExactModel        bool     `json:"exact_model,omitempty" jsonschema:"hydrate candidates upfront to benchmark by exact PIK model ID instead of title keywords (when available)"`
	CreatedSince      string   `json:"created_since,omitempty" jsonschema:"only deals published on/after YYYY-MM-DD or RFC3339"`
	RefreshedSince    string   `json:"refreshed_since,omitempty" jsonschema:"only deals refreshed/bumped on/after YYYY-MM-DD or RFC3339"`
	UpdatedSince      string   `json:"updated_since,omitempty" jsonschema:"only deals updated on/after YYYY-MM-DD or RFC3339"`
	MaxAgeDays        int      `json:"max_age_days,omitempty" jsonschema:"maximum publication age in days"`
	MaxRefreshAgeDays int      `json:"max_refresh_age_days,omitempty" jsonschema:"maximum days since last refresh/bump"`
	Fresh             *bool    `json:"fresh,omitempty" jsonschema:"bypass local HTTP cache for live candidate/detail verification (default true)"`
}

type similarArgs struct {
	IDOrURL       string  `json:"id_or_url,omitempty" jsonschema:"reference listing ID or PIK URL"`
	Query         string  `json:"query,omitempty" jsonschema:"free-text query when not referencing an existing listing ID"`
	CategoryID    int     `json:"category_id,omitempty" jsonschema:"category ID when using query"`
	BrandID       int     `json:"brand_id,omitempty" jsonschema:"brand ID"`
	CantonID      int     `json:"canton_id,omitempty" jsonschema:"canton ID from list_locations"`
	CityID        int     `json:"city_id,omitempty" jsonschema:"city ID from list_cities"`
	PriceMargin   float64 `json:"price_margin,omitempty" jsonschema:"relative +/- price window around reference (default 0.25)"`
	PriceFrom     int     `json:"price_from,omitempty" jsonschema:"minimum price in KM"`
	PriceTo       int     `json:"price_to,omitempty" jsonschema:"maximum price in KM"`
	SameBrand     bool    `json:"same_brand,omitempty" jsonschema:"restrict to same brand as reference"`
	SameState     bool    `json:"same_state,omitempty" jsonschema:"restrict to same condition state as reference"`
	ExcludeNoise  bool    `json:"exclude_noise,omitempty" jsonschema:"exclude broken/wanted/reserved noise"`
	Dedupe        *bool   `json:"dedupe,omitempty" jsonschema:"collapse duplicate ads (default true)"`
	IncludeSold   bool    `json:"include_sold,omitempty" jsonschema:"include sold/reserved listings"`
	MaxCandidates int     `json:"max_candidates,omitempty" jsonschema:"max top candidates to hydrate (default 20)"`
	MaxPages      int     `json:"max_pages,omitempty" jsonschema:"max pages per query (default 2)"`
	Limit         int     `json:"limit,omitempty" jsonschema:"maximum comparable listings to return (default 15)"`
	Fresh         *bool   `json:"fresh,omitempty" jsonschema:"bypass local HTTP cache for live detail verification (default true)"`
}

type suggestPriceArgs struct {
	IDOrURL       string   `json:"id_or_url,omitempty" jsonschema:"draft or active listing ID or PIK URL"`
	Title         string   `json:"title,omitempty" jsonschema:"listing title (for pre-creation estimates or override)"`
	CategoryID    int      `json:"category_id,omitempty" jsonschema:"category ID from suggest_category, find_category, or list_categories"`
	BrandID       int      `json:"brand_id,omitempty" jsonschema:"brand ID from list_brands"`
	ModelID       int      `json:"model_id,omitempty" jsonschema:"model ID from list_models"`
	State         string   `json:"state,omitempty" jsonschema:"item condition: 'new' or 'used'"`
	CantonID      int      `json:"canton_id,omitempty" jsonschema:"optional canton ID from list_locations"`
	CityID        int      `json:"city_id,omitempty" jsonschema:"optional city ID from list_cities"`
	Attrs         []string `json:"attrs,omitempty" jsonschema:"attribute specs CODE:VALUE (e.g. ['godiste:2018','stanje:Novogradnja'])"`
	AreaM2        *float64 `json:"area_m2,omitempty" jsonschema:"real estate area in m2 (scales KM/m2 benchmarks into total KM)"`
	AskingPrice   *float64 `json:"asking_price,omitempty" jsonschema:"target asking price in KM to compare against market stats"`
	MaxCandidates int      `json:"max_candidates,omitempty" jsonschema:"max comparable listings to inspect (default 25)"`
	MaxPages      int      `json:"max_pages,omitempty" jsonschema:"max search pages per benchmark query (default 2)"`
}

func mergePositiveIDs(single int, plural []int) []int {
	var out []int
	seen := make(map[int]bool, len(plural)+1)
	add := func(id int) {
		if id <= 0 || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(single)
	for _, id := range plural {
		add(id)
	}
	return out
}

func joinInts(ids []int) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ",")
}

func (a searchArgs) toQuery() domain.SearchQuery {
	kw := strings.TrimSpace(a.Keyword)
	if kw == "" {
		kw = strings.TrimSpace(a.Query)
	}
	if kws := domain.SplitOrKeywords(kw, a.OrKeywords); len(kws) > 0 {
		kw = kws[0]
	}
	q := domain.SearchQuery{
		Keyword:     kw,
		Attributes:  a.Attributes,
		State:       a.State,
		ListingType: a.ListingType,
		SortBy:      a.SortBy,
		SortOrder:   a.SortOrder,
		PerPage:     a.PerPage,
		Page:        a.Page,
	}
	if catIDs := mergePositiveIDs(a.CategoryID, a.CategoryIDs); len(catIDs) == 1 {
		id := catIDs[0]
		q.CategoryID = &id
	}
	if brandIDs := mergePositiveIDs(a.BrandID, a.BrandIDs); len(brandIDs) == 1 {
		id := brandIDs[0]
		q.BrandID = &id
	} else if len(brandIDs) > 1 {
		q.BrandIDs = brandIDs
	}
	if modelIDs := mergePositiveIDs(a.ModelID, a.ModelIDs); len(modelIDs) == 1 {
		id := modelIDs[0]
		q.ModelID = &id
	} else if len(modelIDs) > 1 {
		q.ModelIDs = modelIDs
	}
	if a.PriceFrom != 0 {
		q.PriceFrom = &a.PriceFrom
	}
	if a.PriceTo != 0 {
		q.PriceTo = &a.PriceTo
	}
	if cantonIDs := mergePositiveIDs(a.CantonID, a.CantonIDs); len(cantonIDs) == 1 {
		id := cantonIDs[0]
		q.CantonID = &id
	} else if len(cantonIDs) > 1 {
		q.CantonIDs = cantonIDs
	}
	if cityIDs := mergePositiveIDs(a.CityID, a.CityIDs); len(cityIDs) == 1 {
		id := cityIDs[0]
		q.CityID = &id
	} else if len(cityIDs) > 1 {
		q.CityIDs = cityIDs
	}
	return q
}

type noArgs struct{}

type listingArgs struct {
	ID            int      `json:"id,omitempty" jsonschema:"numeric listing ID (from search_listings or a pik.ba URL). Either id or id_or_url is required"`
	IDOrURL       string   `json:"id_or_url,omitempty" jsonschema:"numeric listing ID (e.g. '79571154') or full PIK URL (e.g. 'https://olx.ba/artikal/laptop-lenovo-79571154')"`
	IncludeImages *bool    `json:"include_images,omitempty" jsonschema:"include image URL list in compact output (set false to omit images and save tokens)"`
	Fields        []string `json:"fields,omitempty" jsonschema:"optional list of fields to project, e.g. ['id','title','price','description','attributes']"`
	Full          bool     `json:"full,omitempty" jsonschema:"include seller medals, all city entries, slug, and null fields (default compact)"`
	Fresh         *bool    `json:"fresh,omitempty" jsonschema:"bypass local HTTP cache and fetch live detail from PIK (default true)"`
}

type listCategoriesArgs struct {
	Query    string `json:"query,omitempty" jsonschema:"optional category name search query (e.g. 'laptop', 'grafičke kartice')"`
	ParentID int    `json:"parent_id,omitempty" jsonschema:"optional parent category ID; returns direct children or subtree"`
	MaxDepth *int   `json:"max_depth,omitempty" jsonschema:"maximum tree depth (0 = current level only, 1 = current + direct children [default], -1 = full subtree)"`
	Full     bool   `json:"full,omitempty" jsonschema:"return the full nested category tree (equivalent to max_depth=-1)"`
}

type suggestCategoryArgs struct {
	Keyword string `json:"keyword" jsonschema:"keyword to match categories against, e.g. 'audi' or 'stan'"`
}

type findCategoryArgs struct {
	Name string `json:"name" jsonschema:"category name to search for, e.g. 'automobili'"`
}

type listCitiesArgs struct {
	CantonID int   `json:"canton_id,omitempty" jsonschema:"optional canton ID from list_locations (omit to list all cities)"`
	Compact  *bool `json:"compact,omitempty" jsonschema:"omit coordinate objects (default true; set false or full=true to include lat/lon)"`
	Full     bool  `json:"full,omitempty" jsonschema:"include city coordinate objects"`
}

type cityArgs struct {
	CityID int `json:"city_id" jsonschema:"city ID from list_cities"`
}

type categoryArgs struct {
	CategoryID int `json:"category_id" jsonschema:"category ID from list_categories, suggest_category or find_category"`
}

type modelArgs struct {
	CategoryID int `json:"category_id" jsonschema:"category ID from list_categories"`
	BrandID    int `json:"brand_id" jsonschema:"brand ID from list_brands"`
}

type userListingsArgs struct {
	Username string   `json:"username" jsonschema:"PIK seller username"`
	Page     int      `json:"page,omitempty" jsonschema:"result page, 1-based"`
	AllPages bool     `json:"all_pages,omitempty" jsonschema:"fetch multiple pages (bounded by max_pages)"`
	MaxPages int      `json:"max_pages,omitempty" jsonschema:"page bound for all_pages (default 10, max 50)"`
	Fields   []string `json:"fields,omitempty" jsonschema:"optional list of fields to project per item"`
	Compact  *bool    `json:"compact,omitempty" jsonschema:"omit null/empty fields and image URL arrays (default true; set false or full=true for full schema)"`
	Full     bool     `json:"full,omitempty" jsonschema:"return full uncompacted items including null fields and image URLs"`
}

type brandsOutput struct {
	Brands []domain.Brand   `json:"brands"`
	Meta   domain.BrandMeta `json:"meta"`
}

type categoriesOutput struct {
	Categories any `json:"categories"`
	Count      int `json:"count"`
}

type findCategoryOutput struct {
	Categories []domain.CategoryMatch `json:"categories"`
	Count      int                    `json:"count"`
}

func parseFreshnessDate(raw string) (*time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		u := t.UTC()
		return &u, nil
	}
	return nil, fmt.Errorf("invalid date %q (expected YYYY-MM-DD or RFC3339)", raw)
}

func parseFreshnessFilters(createdSince, refreshedSince, updatedSince string, maxAgeDays, maxRefreshAgeDays int) (created, refreshed, updated *time.Time, err error) {
	if maxAgeDays < 0 || maxRefreshAgeDays < 0 {
		return nil, nil, nil, fmt.Errorf("max_age_days and max_refresh_age_days must be zero or positive")
	}
	created, err = parseFreshnessDate(createdSince)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("created_since: %w", err)
	}
	refreshed, err = parseFreshnessDate(refreshedSince)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("refreshed_since: %w", err)
	}
	updated, err = parseFreshnessDate(updatedSince)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("updated_since: %w", err)
	}
	now := time.Now().UTC()
	if maxAgeDays > 0 {
		cutoff := now.Add(-time.Duration(maxAgeDays) * 24 * time.Hour)
		if created == nil || cutoff.After(*created) {
			created = &cutoff
		}
	}
	if maxRefreshAgeDays > 0 {
		cutoff := now.Add(-time.Duration(maxRefreshAgeDays) * 24 * time.Hour)
		if refreshed == nil || cutoff.After(*refreshed) {
			refreshed = &cutoff
		}
	}
	return created, refreshed, updated, nil
}

func isEmptyMCPStubDetail(d *domain.ListingDetail) bool {
	return d == nil || (d.ID == 0 && d.Title == "" && d.Status == "" && d.Price == 0 && d.CreatedAt == 0 && d.Additional.CreatedAt == 0 && d.Additional.UpdatedAt == 0 && len(d.Attributes) == 0)
}

// runMCPSearch mirrors the CLI search pipeline (validated attrs, availability,
// sorting, dedupe, paging) and returns the same schema-v1 document.
func runMCPSearch(ctx context.Context, gateway port.PikGateway, in searchArgs) (domain.SearchDocument, error) {
	createdSince, refreshedSince, updatedSince, err := parseFreshnessFilters(
		in.CreatedSince, in.RefreshedSince, in.UpdatedSince, in.MaxAgeDays, in.MaxRefreshAgeDays,
	)
	if err != nil {
		return domain.SearchDocument{}, err
	}
	fresh := true
	if in.Fresh != nil {
		fresh = *in.Fresh
	}
	liveCtx, tracker := port.WithFetchTracker(ctx)
	if fresh {
		liveCtx = port.WithNoCache(liveCtx)
	}

	rawKeyword := strings.TrimSpace(in.Keyword)
	if rawKeyword == "" {
		rawKeyword = strings.TrimSpace(in.Query)
	}
	keywords := domain.SplitOrKeywords(rawKeyword, in.OrKeywords)
	categoryIDs := mergePositiveIDs(in.CategoryID, in.CategoryIDs)
	brandIDs := mergePositiveIDs(in.BrandID, in.BrandIDs)
	modelIDs := mergePositiveIDs(in.ModelID, in.ModelIDs)
	cantonIDs := mergePositiveIDs(in.CantonID, in.CantonIDs)
	cityIDs := mergePositiveIDs(in.CityID, in.CityIDs)

	q := in.toQuery()
	if q.PerPage <= 0 && !in.AllPages {
		q.PerPage = 20
	}
	if strings.TrimSpace(in.Category) != "" && len(categoryIDs) == 0 {
		catID, _, catErr := resolveCategoryName(ctx, gateway, in.Category)
		if catErr != nil {
			return domain.SearchDocument{}, catErr
		}
		if catID > 0 {
			categoryIDs = []int{catID}
			q.CategoryID = &catID
		}
	}
	if len(categoryIDs) > 1 && len(modelIDs) > 0 {
		return domain.SearchDocument{}, fmt.Errorf("model_id/model_ids require a single category_id")
	}
	if strings.TrimSpace(in.Location) != "" && len(cityIDs) == 0 && len(cantonIDs) == 0 {
		cityID, cantonID, _, locErr := resolveLocationName(ctx, gateway, in.Location)
		if locErr != nil {
			return domain.SearchDocument{}, locErr
		}
		if cityID > 0 {
			cityIDs = []int{cityID}
			q.CityID = &cityID
		} else if cantonID > 0 {
			cantonIDs = []int{cantonID}
			q.CantonID = &cantonID
		}
	}
	switch strings.ToLower(strings.TrimSpace(q.SortBy)) {
	case "relevance":
		q.SortBy = ""
		q.SortOrder = ""
	case "price_asc":
		q.SortBy = domain.SortByPrice
		q.SortOrder = domain.SortOrderAsc
	case "price_desc":
		q.SortBy = domain.SortByPrice
		q.SortOrder = domain.SortOrderDesc
	case "date_desc":
		q.SortBy = domain.SortByRenewedAt
		q.SortOrder = domain.SortOrderDesc
	case "date_asc":
		q.SortBy = domain.SortByRenewedAt
		q.SortOrder = domain.SortOrderAsc
	case "created":
		q.SortBy = domain.SortByCreatedAt
	case "renewed":
		q.SortBy = domain.SortByRenewedAt
	case "pm2", "price-per-m2":
		q.SortBy = domain.SortByPricePerM2
	}
	sellerType := strings.ToLower(strings.TrimSpace(in.SellerType))
	switch sellerType {
	case "", "all":
		sellerType = ""
	case domain.SellerShop, domain.SellerPrivate:
	default:
		return domain.SearchDocument{}, fmt.Errorf("unsupported seller_type %q (use 'all', 'shop', or 'private')", in.SellerType)
	}
	reports := []domain.FilterReport{}
	if len(keywords) == 1 {
		reports = append(reports, domain.FilterReport{Name: "q", Value: keywords[0], Kind: "text", Source: domain.FilterServer, Applied: true})
	} else if len(keywords) > 1 {
		reports = append(reports, domain.FilterReport{Name: "q", Value: strings.Join(keywords, " | "), Kind: "text-or", Source: domain.FilterServer, Applied: true})
	}
	if len(categoryIDs) > 0 {
		reports = append(reports, domain.FilterReport{Name: "category_id", Value: joinInts(categoryIDs), Kind: "id", Source: domain.FilterServer, Applied: true})
	}
	if len(brandIDs) > 0 {
		reports = append(reports, domain.FilterReport{Name: "brand", Value: joinInts(brandIDs), Kind: "id", Source: domain.FilterServer, Applied: true})
	}
	if len(modelIDs) > 0 {
		reports = append(reports, domain.FilterReport{Name: "model", Value: joinInts(modelIDs), Kind: "id", Source: domain.FilterServer, Applied: true})
	}
	if len(cantonIDs) > 0 {
		reports = append(reports, domain.FilterReport{Name: "canton", Value: joinInts(cantonIDs), Kind: "id", Source: domain.FilterServer, Applied: true})
	}
	if len(cityIDs) > 0 {
		reports = append(reports, domain.FilterReport{Name: "city", Value: joinInts(cityIDs), Kind: "id", Source: domain.FilterServer, Applied: true})
	}
	if q.PriceFrom != nil {
		reports = append(reports, domain.FilterReport{Name: "price_from", Value: fmt.Sprint(*q.PriceFrom), Kind: "number", Source: domain.FilterServer, Applied: true})
	}
	if q.PriceTo != nil {
		reports = append(reports, domain.FilterReport{Name: "price_to", Value: fmt.Sprint(*q.PriceTo), Kind: "number", Source: domain.FilterServer, Applied: true})
	}
	if in.BudgetEUR < 0 {
		return domain.SearchDocument{}, fmt.Errorf("budget_eur must be zero or positive")
	}
	if in.BudgetEUR > 0 {
		km := domain.RoundKM(domain.EURToKM(float64(in.BudgetEUR)))
		if q.PriceTo == nil || *q.PriceTo <= 0 || km < *q.PriceTo {
			v := km
			q.PriceTo = &v
		}
		reports = append(reports, domain.FilterReport{
			Name: "budget_eur", Value: fmt.Sprintf("%d EUR = %d KM", in.BudgetEUR, km), Kind: "price", Source: domain.FilterServer, Applied: true,
		})
	}
	if in.MinDiscount < 0 || in.MinDiscount > 100 {
		return domain.SearchDocument{}, fmt.Errorf("min_discount must be between 0 and 100")
	}
	if in.MinPhotos < 0 {
		return domain.SearchDocument{}, fmt.Errorf("min_photos must be zero or positive")
	}
	currency := strings.ToUpper(strings.TrimSpace(in.Currency))
	if currency == "" {
		currency = domain.CurrencyKM
	}
	if currency != domain.CurrencyKM && currency != domain.CurrencyEUR {
		return domain.SearchDocument{}, fmt.Errorf("currency must be KM or EUR, got %q", in.Currency)
	}
	facetFields, err := domain.ValidateFacetFields(in.Facets)
	if err != nil {
		return domain.SearchDocument{}, err
	}
	for _, s := range in.TitleContains {
		if err := domain.ValidateTextPattern(s); err != nil {
			return domain.SearchDocument{}, fmt.Errorf("title_contains: %w", err)
		}
	}
	if q.State != "" {
		reports = append(reports, domain.FilterReport{Name: "state", Value: q.State, Kind: "enum", Source: domain.FilterServer, Applied: true})
	}
	if q.ListingType != "" {
		reports = append(reports, domain.FilterReport{Name: "listing_type", Value: q.ListingType, Kind: "enum", Source: domain.FilterServer, Applied: true})
	}

	if in.RadiusKM != nil && *in.RadiusKM < 0 {
		return domain.SearchDocument{}, fmt.Errorf("radius_km must be zero or positive")
	}

	var docWarnings []string
	posIntPtr := func(v int) *int {
		if v <= 0 {
			return nil
		}
		c := v
		return &c
	}
	minYear, maxYear := posIntPtr(in.MinYear), posIntPtr(in.MaxYear)
	minKM, maxKM := posIntPtr(in.MinKM), posIntPtr(in.MaxKM)
	minPower, maxPower := domain.ResolvePowerBounds(posIntPtr(in.MinPower), posIntPtr(in.MaxPower), posIntPtr(in.MinHP), posIntPtr(in.MaxHP))
	minRAMGB, maxRAMGB := posIntPtr(in.MinRAMGB), posIntPtr(in.MaxRAMGB)
	minSSDGB, minCPUGen := posIntPtr(in.MinSSDGB), posIntPtr(in.MinCPUGen)

	specs := domain.SplitAttributeSpecs(in.Attrs)
	if strings.TrimSpace(in.Attributes) != "" {
		specs = append(specs, domain.SplitAttributeSpecs([]string{in.Attributes})...)
	}
	if len(specs) > 0 {
		if len(categoryIDs) == 0 {
			return domain.SearchDocument{}, fmt.Errorf("attribute filters require category_id or category so the codes can be validated")
		}
		if len(categoryIDs) > 1 {
			return domain.SearchDocument{}, fmt.Errorf("attribute filters require a single category_id")
		}
	}
	catFilters, err := service.ResolveCategoryFilters(ctx, gateway, q.CategoryID, specs, service.DerivedFilterInput{
		Fuel:         in.Fuel,
		Transmission: in.Transmission,
		MinYear:      minYear,
		MaxYear:      maxYear,
		MinKM:        minKM,
		MaxKM:        maxKM,
		MinPower:     minPower,
		MaxPower:     maxPower,
		MinRAMGB:     minRAMGB,
		MaxRAMGB:     maxRAMGB,
		MinSSDGB:     minSSDGB,
		CPU:          in.CPU,
		MinCPUGen:    minCPUGen,
		RAMType:      in.RAMType,
	}, func(warn string) {
		docWarnings = append(docWarnings, warn)
	})
	if err != nil {
		return domain.SearchDocument{}, err
	}
	if len(catFilters.ServerAttrs) > 0 {
		q.ServerAttributes = catFilters.ServerAttrs
		q.Attributes = "" // validated specs replace the legacy raw string
	}
	reports = append(reports, catFilters.Reports...)

	sortField := q.SortBy
	sortOrder := q.SortOrder
	if sortField != "" {
		switch sortField {
		case domain.SortByPrice, domain.SortByCreatedAt, domain.SortByRenewedAt, domain.SortByYear, domain.SortByKM, domain.SortByDistance, domain.SortByDiscount, domain.SortByPricePerM2:
		default:
			return domain.SearchDocument{}, fmt.Errorf("unsupported sort_by %q (use price, created_at, renewed_at, year, km, distance, discount or price_per_m2)", sortField)
		}
	}
	if sortField == domain.SortByDistance && strings.TrimSpace(in.Near) == "" {
		return domain.SearchDocument{}, fmt.Errorf("sort_by 'distance' requires near")
	}
	if sortOrder != "" && sortOrder != domain.SortOrderAsc && sortOrder != domain.SortOrderDesc {
		return domain.SearchDocument{}, fmt.Errorf("sort_order must be asc or desc")
	}
	if sortField == domain.SortByPricePerM2 || sortField == domain.SortByDistance || sortField == domain.SortByDiscount {
		q.SortBy = ""
		q.SortOrder = ""
	}

	var nearPoint *domain.GeoPoint
	var radiusKM float64
	if strings.TrimSpace(in.Near) != "" {
		nearPoint, err = service.ResolveNearPoint(ctx, gateway, in.Near)
		if err != nil {
			return domain.SearchDocument{}, err
		}
		if in.RadiusKM != nil {
			radiusKM = *in.RadiusKM
		} else if sortField == domain.SortByDistance {
			radiusKM = 0
		} else {
			radiusKM = 50
		}
		nearVal := strings.TrimSpace(in.Near)
		if radiusKM == 0 {
			nearVal = fmt.Sprintf("%s (sort only)", nearVal)
		}
		reports = append(reports, domain.FilterReport{
			Name: "near", Value: nearVal, Kind: "distance", Source: domain.FilterClient, Applied: true,
		})
	}

	availableOnly := true
	if in.AvailableOnly != nil {
		availableOnly = *in.AvailableOnly
	}
	availability := domain.AvailabilityAvailable
	if !availableOnly {
		availability = domain.AvailabilityAll
	}
	reports = append(reports, domain.FilterReport{
		Name: "availability", Value: map[bool]string{true: "available", false: "all"}[availableOnly],
		Kind: "bool", Source: domain.FilterClient, Applied: true,
	})

	page := q.Page
	if page <= 0 {
		page = 1
	}
	if in.FastCount {
		_, stats, err := fetchMCPSearch(liveCtx, gateway, q, categoryIDs, keywords, page, false, 1, nil)
		if err != nil {
			return domain.SearchDocument{}, err
		}
		searchFetchedAt := time.Now().UTC()
		searchFromCache := false
		if rec, ok := tracker.LatestForSubstring("/search"); ok && !rec.FetchedAt.IsZero() {
			searchFetchedAt = rec.FetchedAt
			searchFromCache = rec.FromCache
		}
		count := stats.Total
		docWarnings = append(docWarnings, "fast_count returns raw server total from page 1 without applying client-side filters")
		doc := domain.SearchDocument{
			SchemaVersion:       domain.SchemaVersion,
			FetchedAt:           searchFetchedAt.Format(time.RFC3339),
			FromCache:           boolPtr(searchFromCache),
			Source:              "search",
			AuthoritativeSource: "get_listing (detail)",
			Count:               &count,
			Meta:                stats,
			Filters:             reports,
			Warnings:            docWarnings,
		}
		if strings.TrimSpace(in.Currency) != "" {
			doc.Currency = currency
		}
		return doc, nil
	}

	maxPages := in.MaxPages
	if maxPages <= 0 {
		maxPages = 10
	}
	if maxPages > 50 {
		maxPages = 50
	}

	pr := progressFromContext(ctx)
	excludeTitle := append([]string{}, in.ExcludeTitle...)
	excludeTitle = append(excludeTitle, in.ExcludeKeywords...)
	descExcludes := append([]string{}, in.DescExcludes...)
	descExcludes = append(descExcludes, in.ExcludeKeywords...)
	requireList := splitRequireList(in.Require)
	needFullDetails := in.VerifyDetails || createdSince != nil || updatedSince != nil ||
		in.HasDescription || in.Delivery || len(requireList) > 0 ||
		len(in.DescContains) > 0 || len(descExcludes) > 0 || catFilters.NeedDetails
	needDetails := needFullDetails || in.IncludeSnippets

	var onPage func(pagesFetched, plannedPages, adsFetched int)
	if pr.Enabled() && (in.AllPages || len(categoryIDs) > 1 || len(keywords) > 1) {
		onPage = func(pagesFetched, plannedPages, adsFetched int) {
			total := 0.0
			msg := fmt.Sprintf("fetched page %d (%d listings)", pagesFetched, adsFetched)
			if !needDetails && plannedPages > 0 {
				total = float64(plannedPages)
				msg = fmt.Sprintf("fetched page %d/%d (%d listings)", pagesFetched, plannedPages, adsFetched)
			}
			pr.Report(ctx, float64(pagesFetched), total, msg)
		}
	}

	ads, stats, err := fetchMCPSearch(liveCtx, gateway, q, categoryIDs, keywords, page, in.AllPages, maxPages, onPage)
	if err != nil {
		return domain.SearchDocument{}, err
	}

	categoryID := 0
	if len(categoryIDs) == 1 {
		categoryID = categoryIDs[0]
	}
	categoryBrands := enrichSearchResults(ctx, gateway, ads, categoryIDs...)

	exBrandIDs, exBrandNames, err := domain.ResolveBrandExclusions(categoryBrands, categoryID, in.ExcludeBrand)
	if err != nil {
		return domain.SearchDocument{}, err
	}
	exModelIDs, exModelNames, err := resolveMCPExcludeModels(ctx, gateway, categoryID, brandIDs, in.ExcludeModel)
	if err != nil {
		return domain.SearchDocument{}, err
	}

	filters := domain.ListingFilters{
		Availability:     availability,
		SellerType:       sellerType,
		MinPhotos:        in.MinPhotos,
		MinPrice:         q.PriceFrom,
		MaxPrice:         q.PriceTo,
		HasPrice:         in.HasPrice,
		HasDescription:   in.HasDescription,
		OnlyDiscounted:   in.OnlyDiscounted,
		MinDiscount:      in.MinDiscount,
		StrictCity:       in.StrictCity,
		ExcludeSponsored: in.ExcludeSponsored,
		ExcludeNoise:     in.ExcludeNoise,
		ExcludeForeign:   in.ExcludeForeign,
		TitleContains:    in.TitleContains,
		ExcludeTitle:     excludeTitle,
		ExcludeBrandIDs:  exBrandIDs,
		ExcludeBrands:    exBrandNames,
		ExcludeModelIDs:  exModelIDs,
		ExcludeModels:    exModelNames,
		DescContains:     in.DescContains,
		DescExcludes:     descExcludes,
		Require:          requireList,
		Delivery:         in.Delivery,
		Fuel:             in.Fuel,
		Transmission:     service.CanonicalTransmission(in.Transmission),
		MinYear:          minYear,
		MaxYear:          maxYear,
		MinKM:            minKM,
		MaxKM:            maxKM,
		MinPower:         minPower,
		MaxPower:         maxPower,
		MinRAMGB:         minRAMGB,
		MaxRAMGB:         maxRAMGB,
		MinSSDGB:         minSSDGB,
		CPU:              in.CPU,
		MinCPUGen:        minCPUGen,
		RAMType:          in.RAMType,
		AttrChecks:       catFilters.ClientAttrChecks,
		Near:             nearPoint,
		RadiusKM:         radiusKM,
		CreatedSince:     createdSince,
		RefreshedSince:   refreshedSince,
		UpdatedSince:     updatedSince,
	}
	if in.OnlyDiscounted {
		reports = append(reports, domain.FilterReport{
			Name: "only_discounted", Value: "true", Kind: "bool", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.MinDiscount > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "min_discount", Value: fmt.Sprintf("%.0f%%", in.MinDiscount), Kind: "number", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.Delivery {
		reports = append(reports, domain.FilterReport{
			Name: "delivery", Value: "true", Kind: "bool", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.MinPhotos > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "min_photos", Value: fmt.Sprint(in.MinPhotos), Kind: "number", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.HasDescription {
		reports = append(reports, domain.FilterReport{
			Name: "has_description", Value: "true", Kind: "bool", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(requireList) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "require", Value: strings.Join(requireList, ","), Kind: "equipment", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(in.TitleContains) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "title_contains", Value: strings.Join(in.TitleContains, ","), Kind: "text", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.ExcludeSponsored {
		reports = append(reports, domain.FilterReport{
			Name: "exclude_sponsored", Value: "true", Kind: "bool", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(in.ExcludeTitle) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "exclude_title", Value: strings.Join(in.ExcludeTitle, ","), Kind: "text", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(in.ExcludeKeywords) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "exclude_keywords", Value: strings.Join(in.ExcludeKeywords, ","), Kind: "text", Source: domain.FilterClient, Applied: true,
		})
	}
	if sellerType != "" {
		reports = append(reports, domain.FilterReport{
			Name: "seller_type", Value: sellerType, Kind: "enum", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(in.DescContains) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "desc_contains", Value: strings.Join(in.DescContains, ","), Kind: "text", Source: domain.FilterClient, Applied: true,
		})
	}
	if len(in.DescExcludes) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "desc_excludes", Value: strings.Join(in.DescExcludes, ","), Kind: "text", Source: domain.FilterClient, Applied: true,
		})
	}
	if createdSince != nil {
		reports = append(reports, domain.FilterReport{
			Name: "created_since", Value: createdSince.Format(time.RFC3339), Kind: "date", Source: domain.FilterClient, Applied: true,
		})
	}
	if refreshedSince != nil {
		reports = append(reports, domain.FilterReport{
			Name: "refreshed_since", Value: refreshedSince.Format(time.RFC3339), Kind: "date", Source: domain.FilterClient, Applied: true,
		})
	}
	if updatedSince != nil {
		reports = append(reports, domain.FilterReport{
			Name: "updated_since", Value: updatedSince.Format(time.RFC3339), Kind: "date", Source: domain.FilterClient, Applied: true,
		})
	}
	if rawBrands := domain.SplitCommaValues(in.ExcludeBrand); len(rawBrands) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "exclude_brand", Value: strings.Join(rawBrands, ","), Kind: "brand", Source: domain.FilterClient, Applied: true,
		})
	}
	if rawModels := domain.SplitCommaValues(in.ExcludeModel); len(rawModels) > 0 {
		reports = append(reports, domain.FilterReport{
			Name: "exclude_model", Value: strings.Join(rawModels, ","), Kind: "model", Source: domain.FilterClient, Applied: true,
		})
	}
	if in.StrictCity && len(cityIDs) > 0 {
		filters.TargetCities, filters.OtherCities = service.ResolveStrictCityNames(ctx, gateway, cityIDs, nil)
	}
	for i := range ads {
		ads[i].Enrich()
	}
	var hydrated map[int]*domain.ListingDetail
	if needDetails {
		ads = domain.ApplyPreDetailFilters(ads, filters).Ads
		// On PIK, date >= created_at, so cards bumped before created_since cannot be created on/after created_since.
		if createdSince != nil {
			kept := ads[:0]
			for _, ad := range ads {
				if ad.CreatedAt > 0 {
					if ad.CreatedAt >= createdSince.Unix() {
						kept = append(kept, ad)
					}
					continue
				}
				if ad.Date == 0 || ad.Date >= createdSince.Unix() {
					kept = append(kept, ad)
				}
			}
			ads = kept
		}
		maxHydrate := 50
		if !needFullDetails && in.IncludeSnippets {
			maxHydrate = 20
		}
		toHydrate := ads
		if len(toHydrate) > maxHydrate {
			toHydrate = toHydrate[:maxHydrate]
			docWarnings = append(docWarnings, fmt.Sprintf("detail verification capped at first %d of %d matched listings", maxHydrate, len(ads)))
		}
		if len(toHydrate) > 0 {
			var hydrateProgress func(done, total int)
			if pr.Enabled() {
				base := pr.Current()
				total := base + float64(len(toHydrate))
				hydrateProgress = func(_, n int) {
					pr.StepFunc(ctx, total, func(step float64) string {
						return fmt.Sprintf("hydrating listing details (%d/%d)", int(step-base), n)
					})
				}
			}
			hydrated = service.HydrateDetails(liveCtx, gateway, toHydrate, 4, hydrateProgress, nil)
			for id, d := range hydrated {
				if isEmptyMCPStubDetail(d) {
					delete(hydrated, id)
				}
			}
		}
		ads = domain.ApplyFilters(ads, hydrated, filters).Ads
	} else {
		ads = domain.ApplyFilters(ads, nil, filters).Ads
	}
	if sortField == domain.SortByPricePerM2 {
		const maxAutoAreaHydrate = 100
		var missing []domain.Ad
		for _, ad := range ads {
			if ad.Price > 0 && domain.IsRealEstateCategory(ad.CategoryID) {
				if area, _ := domain.ExtractAreaM2(ad, hydrated[ad.ID]); area == nil {
					missing = append(missing, ad)
				}
			}
		}
		if len(missing) > 0 && len(missing) <= maxAutoAreaHydrate {
			var areaProgress func(done, total int)
			if pr.Enabled() {
				base := pr.Current()
				total := base + float64(len(missing))
				areaProgress = func(_, n int) {
					pr.StepFunc(ctx, total, func(step float64) string {
						return fmt.Sprintf("hydrating real-estate area details (%d/%d)", int(step-base), n)
					})
				}
			}
			extra := service.HydrateDetails(liveCtx, gateway, missing, 2, areaProgress, nil)
			if len(extra) > 0 {
				if hydrated == nil {
					hydrated = extra
				} else {
					for id, d := range extra {
						hydrated[id] = d
					}
				}
				ads = domain.ApplyFilters(ads, hydrated, filters).Ads
			}
		}
	}

	if sortField != "" {
		order := sortOrder
		if order == "" {
			order = domain.SortOrderAsc
			if sortField == domain.SortByCreatedAt || sortField == domain.SortByRenewedAt || sortField == domain.SortByDiscount {
				order = domain.SortOrderDesc
			}
		}
		domain.SortAds(ads, sortField, order)
		src := domain.FilterSort
		if sortField == domain.SortByPricePerM2 || sortField == domain.SortByDistance || sortField == domain.SortByDiscount {
			src = domain.FilterClient
		}
		reports = append(reports, domain.FilterReport{
			Name: "sort", Value: sortField + " " + order, Kind: "sort", Source: src, Applied: true,
		})
	}

	dedupe := true
	if in.Dedupe != nil {
		dedupe = *in.Dedupe
	}
	if dedupe || in.DedupeCrossSeller {
		res := domain.DedupeWithOptions(ads, false, domain.DedupeOptions{
			CrossSeller: in.DedupeCrossSeller,
		})
		ads = res.Ads
		reports = append(reports, domain.FilterReport{
			Name: "dedupe", Value: fmt.Sprintf("%d groups", res.Groups), Kind: "dedupe",
			Source: domain.FilterClient, Applied: true,
		})
	}

	var facetResults []domain.Facet
	if len(facetFields) > 0 {
		facetResults = domain.Facets(ads, facetFields)
	}
	if in.PriceStats {
		stats.PriceStats = domain.ConvertPriceStats(domain.ComputePriceStats(ads), currency)
	}
	stats.Matched = len(ads)

	searchFetchedAt := time.Now().UTC()
	searchFromCache := false
	if rec, ok := tracker.LatestForSubstring("/search"); ok && !rec.FetchedAt.IsZero() {
		searchFetchedAt = rec.FetchedAt
		searchFromCache = rec.FromCache
	}
	if in.CountOnly {
		count := len(ads)
		stats.Returned = 0
		doc := domain.SearchDocument{
			SchemaVersion:       domain.SchemaVersion,
			FetchedAt:           searchFetchedAt.Format(time.RFC3339),
			FromCache:           boolPtr(searchFromCache),
			Source:              "search",
			AuthoritativeSource: "get_listing (detail)",
			Count:               &count,
			Meta:                stats,
			Filters:             reports,
			Facets:              facetResults,
			Warnings:            docWarnings,
		}
		if strings.TrimSpace(in.Currency) != "" {
			doc.Currency = currency
		}
		return doc, nil
	}
	items := make([]domain.SearchItem, 0, len(ads))
	for _, ad := range ads {
		d := hydrated[ad.ID]
		item := domain.NewSearchItem(ad, d)
		itemFetchedAt := searchFetchedAt
		itemFromCache := searchFromCache
		if d != nil {
			if rec, ok := tracker.LatestForSubstring(fmt.Sprintf("/listings/%d", ad.ID)); ok && !rec.FetchedAt.IsZero() {
				itemFetchedAt = rec.FetchedAt
				itemFromCache = rec.FromCache
			}
		}
		item.StampFetch(itemFetchedAt, itemFromCache)
		if in.IncludeSnippets && !needFullDetails && !in.Full {
			item.Detail = nil
		}
		items = append(items, item)
	}
	stats.Returned = len(items)
	doc := domain.SearchDocument{
		SchemaVersion:       domain.SchemaVersion,
		FetchedAt:           searchFetchedAt.Format(time.RFC3339),
		FromCache:           boolPtr(searchFromCache),
		Source:              "search",
		AuthoritativeSource: "get_listing (detail)",
		Items:               items,
		Meta:                stats,
		Filters:             reports,
		Facets:              facetResults,
		Warnings:            docWarnings,
	}
	if strings.TrimSpace(in.Currency) != "" {
		doc.Currency = currency
	}
	return doc, nil
}

func splitRequireList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// fetchMCPSearch fetches one or more (category, keyword) sub-queries, merging
// results and deduplicating exact listing IDs across sub-queries while
// preserving bounded max_pages and total request caps.
func fetchMCPSearch(
	ctx context.Context,
	gateway port.PikGateway,
	base domain.SearchQuery,
	categoryIDs []int,
	keywords []string,
	startPage int,
	allPages bool,
	maxPages int,
	onPage func(pagesFetched, plannedPages, adsFetched int),
) ([]domain.Ad, domain.PageStats, error) {
	kws := keywords
	if len(kws) == 0 {
		kws = []string{base.Keyword}
	}
	var cats []*int
	if len(categoryIDs) == 0 {
		cats = []*int{base.CategoryID}
	} else {
		cats = make([]*int, 0, len(categoryIDs))
		for _, id := range categoryIDs {
			v := id
			cats = append(cats, &v)
		}
	}

	fetchOne := func(q domain.SearchQuery, limit int, report func(pagesFetched, plannedPages, adsFetched int)) ([]domain.Ad, domain.PageStats, error) {
		page := startPage
		var ads []domain.Ad
		stats := domain.PageStats{CurrentPage: page, PerPage: q.PerPage}
		pages := 0
		planned := 0
		for {
			q.Page = page
			res, err := gateway.SearchAds(ctx, q)
			if err != nil {
				return nil, stats, err
			}
			for _, ad := range res.Ads {
				if q.CategoryID != nil && ad.CategoryID == 0 {
					ad.CategoryID = *q.CategoryID
				}
				ads = append(ads, ad)
			}
			pages++
			if pages == 1 {
				stats.Total = res.Meta.Total
				stats.Pages = res.Meta.LastPage
				stats.PerPage = res.Meta.PerPage
				if stats.PerPage == 0 {
					stats.PerPage = q.PerPage
				}
				if allPages && stats.Pages > 0 {
					planned = stats.Pages - startPage + 1
					if planned < 1 {
						planned = 1
					}
					if planned > limit {
						planned = limit
					}
				} else if !allPages {
					planned = 1
				}
			}
			if report != nil {
				report(pages, planned, len(ads))
			}
			if !allPages || pages >= limit {
				break
			}
			if res.Meta.LastPage <= 0 || page >= res.Meta.LastPage || len(res.Ads) == 0 {
				break
			}
			page++
		}
		stats.CurrentPage = page
		stats.Fetched = len(ads)
		stats.PagesFetched = pages
		if stats.Pages > 0 && page < stats.Pages {
			stats.HasMore = true
		}
		return ads, stats, nil
	}

	if len(cats) == 1 && len(kws) == 1 {
		sub := base
		sub.CategoryID = cats[0]
		sub.Keyword = kws[0]
		return fetchOne(sub, maxPages, onPage)
	}

	const maxTotalPages = 50
	seen := make(map[int]bool)
	var merged []domain.Ad
	stats := domain.PageStats{CurrentPage: startPage, Pages: 1, PerPage: base.PerPage}
	allExhausted := true
	maxLastPage := 1
	maxCurPage := startPage
	totalPagesFetched := 0
	for _, cat := range cats {
		for _, kw := range kws {
			remaining := maxTotalPages - totalPagesFetched
			if remaining <= 0 {
				allExhausted = false
				break
			}
			subLimit := maxPages
			if subLimit > remaining {
				subLimit = remaining
			}
			sub := base
			sub.CategoryID = cat
			sub.Keyword = kw
			var subReport func(pagesFetched, plannedPages, adsFetched int)
			if onPage != nil {
				pagesBefore := totalPagesFetched
				adsBefore := len(merged)
				subReport = func(subPages, _, subAds int) {
					onPage(pagesBefore+subPages, 0, adsBefore+subAds)
				}
			}
			ads, subStats, err := fetchOne(sub, subLimit, subReport)
			if err != nil {
				return nil, stats, err
			}
			totalPagesFetched += subStats.PagesFetched
			stats.Total += subStats.Total
			if stats.PerPage == 0 && subStats.PerPage > 0 {
				stats.PerPage = subStats.PerPage
			}
			if subStats.Pages > maxLastPage {
				maxLastPage = subStats.Pages
			}
			if subStats.CurrentPage > maxCurPage {
				maxCurPage = subStats.CurrentPage
			}
			if subStats.HasMore || (subStats.Pages > 0 && subStats.Pages > subStats.CurrentPage) {
				allExhausted = false
			}
			for _, ad := range ads {
				if ad.ID != 0 && seen[ad.ID] {
					continue
				}
				if ad.ID != 0 {
					seen[ad.ID] = true
				}
				merged = append(merged, ad)
			}
		}
	}
	stats.CurrentPage = maxCurPage
	stats.PagesFetched = totalPagesFetched
	if allExhausted {
		stats.Pages = maxCurPage
		stats.Total = len(merged)
	} else {
		stats.Pages = maxLastPage
		stats.HasMore = true
		if len(merged) > stats.Total {
			stats.Total = len(merged)
		}
	}
	stats.Fetched = len(merged)
	return merged, stats, nil
}

func runMCPDeals(ctx context.Context, gateway port.PikGateway, in dealsArgs) (domain.DealsDocument, error) {
	catIDs := append([]int{}, in.CategoryIDs...)
	if in.CategoryID != 0 {
		found := false
		for _, id := range catIDs {
			if id == in.CategoryID {
				found = true
				break
			}
		}
		if !found {
			catIDs = append(catIDs, in.CategoryID)
		}
	}
	var priceFrom, priceTo *int
	if in.PriceFrom != 0 {
		v := in.PriceFrom
		priceFrom = &v
	}
	if in.PriceTo != 0 {
		v := in.PriceTo
		priceTo = &v
	}
	var cantons, cities []int
	if in.CantonID != 0 {
		cantons = []int{in.CantonID}
	}
	if in.CityID != 0 {
		cities = []int{in.CityID}
	}
	var brandIDs, modelIDs []int
	if in.BrandID != 0 {
		brandIDs = []int{in.BrandID}
	}
	if in.ModelID != 0 {
		modelIDs = []int{in.ModelID}
	}
	var minYear, maxYear, minKM, maxKM *int
	if in.MinYear != 0 {
		v := in.MinYear
		minYear = &v
	}
	if in.MaxYear != 0 {
		v := in.MaxYear
		maxYear = &v
	}
	if in.MinKM != 0 {
		v := in.MinKM
		minKM = &v
	}
	if in.MaxKM != 0 {
		v := in.MaxKM
		maxKM = &v
	}
	hasPrice := true
	if in.HasPrice != nil {
		hasPrice = *in.HasPrice
	}
	excludeNoise := true
	if in.ExcludeNoise != nil {
		excludeNoise = *in.ExcludeNoise
	}
	verifyDetails := true
	if in.VerifyDetails != nil {
		verifyDetails = *in.VerifyDetails
	}
	minDiscount := in.MinDiscount
	if minDiscount == 0 {
		minDiscount = 15
	}
	limit := in.Limit
	if limit == 0 {
		limit = 10
	}

	var minRAMGB, maxRAMGB, minSSDGB, minCPUGen *int
	if in.MinRAMGB > 0 {
		v := in.MinRAMGB
		minRAMGB = &v
	}
	if in.MaxRAMGB > 0 {
		v := in.MaxRAMGB
		maxRAMGB = &v
	}
	if in.MinSSDGB > 0 {
		v := in.MinSSDGB
		minSSDGB = &v
	}
	if in.MinCPUGen > 0 {
		v := in.MinCPUGen
		minCPUGen = &v
	}

	var exBrandIDs []int
	exBrandNames := domain.SplitCommaValues(in.ExcludeBrand)
	if len(catIDs) == 1 && len(exBrandNames) > 0 {
		if brands, _, bErr := gateway.Brands(ctx, catIDs[0]); bErr == nil && len(brands) > 0 {
			ids, names, rErr := domain.ResolveBrandExclusions(brands, catIDs[0], in.ExcludeBrand)
			if rErr != nil {
				return domain.DealsDocument{}, rErr
			}
			exBrandIDs, exBrandNames = ids, names
		}
	}
	singleCatID := 0
	if len(catIDs) == 1 {
		singleCatID = catIDs[0]
	}
	exModelIDs, exModelNames, err := resolveMCPExcludeModels(ctx, gateway, singleCatID, brandIDs, in.ExcludeModel)
	if err != nil {
		return domain.DealsDocument{}, err
	}

	createdSince, refreshedSince, updatedSince, err := parseFreshnessFilters(
		in.CreatedSince, in.RefreshedSince, in.UpdatedSince, in.MaxAgeDays, in.MaxRefreshAgeDays,
	)
	if err != nil {
		return domain.DealsDocument{}, err
	}
	fresh := true
	if in.Fresh != nil {
		fresh = *in.Fresh
	}

	var preWarnings []string
	maxPages := in.MaxPages
	scanAll := in.All
	if mcpDealsMaxPages > 0 {
		if scanAll {
			scanAll = false
			if maxPages <= 0 || maxPages > mcpDealsMaxPages {
				maxPages = mcpDealsMaxPages
			}
			preWarnings = append(preWarnings, fmt.Sprintf("find_deals capped at %d page(s) per category in MCP mode to stay within latency budget", maxPages))
		} else if maxPages > mcpDealsMaxPages {
			maxPages = mcpDealsMaxPages
			preWarnings = append(preWarnings, fmt.Sprintf("find_deals max_pages capped at %d in MCP mode", maxPages))
		}
	}

	var dealsProgress func(string)
	if pr := progressFromContext(ctx); pr.Enabled() {
		dealsProgress = func(msg string) {
			pr.Step(ctx, 0, msg)
		}
	}

	outcome, err := service.FindDealsWithMeta(ctx, gateway, service.DealsRequest{
		Keyword:             in.Keyword,
		CategoryIDs:         catIDs,
		BrandIDs:            brandIDs,
		ModelIDs:            modelIDs,
		PriceFrom:           priceFrom,
		PriceTo:             priceTo,
		CantonIDs:           cantons,
		CityIDs:             cities,
		State:               in.State,
		SellerType:          in.SellerType,
		AttrSpecs:           in.Attrs,
		Fuel:                in.Fuel,
		Transmission:        in.Transmission,
		MinYear:             minYear,
		MaxYear:             maxYear,
		MinKM:               minKM,
		MaxKM:               maxKM,
		MinRAMGB:            minRAMGB,
		MaxRAMGB:            maxRAMGB,
		MinSSDGB:            minSSDGB,
		CPU:                 in.CPU,
		MinCPUGen:           minCPUGen,
		RAMType:             in.RAMType,
		MinDiscount:         minDiscount,
		MaxCandidates:       in.MaxCandidates,
		MaxPages:            maxPages,
		All:                 scanAll,
		Limit:               limit,
		Buckets:             in.Buckets,
		PerBucket:           in.PerBucket,
		IncludeSold:         in.IncludeSold,
		HasPrice:            hasPrice,
		StrictCity:          in.StrictCity,
		ExcludeNoise:        excludeNoise,
		ExcludeForeign:      in.ExcludeForeign,
		ExcludeTitle:        in.ExcludeTitle,
		ExcludeBrandIDs:     exBrandIDs,
		ExcludeBrands:       exBrandNames,
		ExcludeModelIDs:     exModelIDs,
		ExcludeModels:       exModelNames,
		DedupeCrossSeller:   in.DedupeCrossSeller,
		Details:             in.Details,
		VerifyDetails:       verifyDetails,
		ExactModel:          in.ExactModel,
		PerUnit:             in.PerUnit,
		CreatedSince:        createdSince,
		RefreshedSince:      refreshedSince,
		UpdatedSince:        updatedSince,
		Fresh:               fresh,
		TimeBudget:          mcpDealsTimeBudget,
		MaxBenchmarkQueries: mcpDealsMaxBenchmarkQueries,
		OnProgress:          dealsProgress,
	})
	if err != nil {
		return domain.DealsDocument{}, err
	}
	deals := outcome.Items
	if deals == nil {
		deals = []domain.DealItem{}
	}
	sessionVerified := verifyDetails
	warnings := append(preWarnings, outcome.Warnings...)
	for _, d := range deals {
		if d.DetailsFetched == nil || !*d.DetailsFetched {
			sessionVerified = false
		}
		warnings = append(warnings, d.Warnings...)
	}
	return domain.DealsDocument{
		SchemaVersion:   domain.SchemaVersion,
		FetchedAt:       time.Now().UTC().Format(time.RFC3339),
		SessionVerified: sessionVerified,
		Partial:         outcome.Partial,
		PartialReason:   outcome.PartialReason,
		Items:           deals,
		Warnings:        domain.DedupeStrings(warnings),
	}, nil
}

func resolveMCPExcludeModels(ctx context.Context, gateway port.PikGateway, categoryID int, brandIDs []int, values []string) ([]int, []string, error) {
	if categoryID <= 0 || len(brandIDs) == 0 {
		return domain.ResolveModelExclusions(nil, values)
	}
	var allModels []domain.Model
	for _, brandID := range brandIDs {
		if brandID <= 0 {
			continue
		}
		models, err := gateway.Models(ctx, categoryID, brandID)
		if err != nil {
			continue
		}
		allModels = append(allModels, models...)
	}
	return domain.ResolveModelExclusions(allModels, values)
}

func runMCPSimilar(ctx context.Context, gateway port.PikGateway, in similarArgs) (service.SimilarDocument, error) {
	var priceFrom, priceTo *int
	if in.PriceFrom != 0 {
		v := in.PriceFrom
		priceFrom = &v
	}
	if in.PriceTo != 0 {
		v := in.PriceTo
		priceTo = &v
	}
	var cantons, cities []int
	if in.CantonID != 0 {
		cantons = []int{in.CantonID}
	}
	if in.CityID != 0 {
		cities = []int{in.CityID}
	}
	dedupe := true
	if in.Dedupe != nil {
		dedupe = *in.Dedupe
	}
	limit := in.Limit
	if limit == 0 {
		limit = 15
	}
	fresh := true
	if in.Fresh != nil {
		fresh = *in.Fresh
	}
	return service.FindSimilar(ctx, gateway, service.SimilarRequest{
		IDOrURL:       in.IDOrURL,
		Query:         in.Query,
		CategoryID:    in.CategoryID,
		BrandID:       in.BrandID,
		CantonIDs:     cantons,
		CityIDs:       cities,
		PriceMargin:   in.PriceMargin,
		PriceFrom:     priceFrom,
		PriceTo:       priceTo,
		SameBrand:     in.SameBrand,
		SameState:     in.SameState,
		ExcludeNoise:  in.ExcludeNoise,
		Dedupe:        dedupe,
		IncludeSold:   in.IncludeSold,
		MaxCandidates: in.MaxCandidates,
		MaxPages:      in.MaxPages,
		Limit:         limit,
		Fresh:         fresh,
	})
}

func runMCPGetListing(ctx context.Context, gateway port.PikGateway, in listingArgs) (*domain.DetailDoc, error) {
	id := in.ID
	if strings.TrimSpace(in.IDOrURL) != "" {
		parsed, err := domain.ParseListingID(in.IDOrURL)
		if err != nil {
			return nil, fmt.Errorf("[INVALID_ID_OR_URL] %w (expected a numeric listing ID or PIK artikal URL)", err)
		}
		id = parsed
	}
	if id <= 0 {
		return nil, fmt.Errorf("[INVALID_ID_OR_URL] id or id_or_url must provide a positive listing ID or PIK artikal URL")
	}
	fresh := true
	if in.Fresh != nil {
		fresh = *in.Fresh
	}
	liveCtx, tracker := port.WithFetchTracker(ctx)
	if fresh {
		liveCtx = port.WithNoCache(liveCtx)
	}
	d, err := gateway.Listing(liveCtx, id)
	if err != nil {
		return nil, err
	}
	service.NormalizeListingAttributeTypes(ctx, gateway, &d)
	doc := domain.NewDetailDoc(d)
	fetchedAt := time.Now().UTC()
	fromCache := false
	if rec, ok := tracker.LatestForSubstring(fmt.Sprintf("/listings/%d", id)); ok && !rec.FetchedAt.IsZero() {
		fetchedAt = rec.FetchedAt
		fromCache = rec.FromCache
	}
	doc.StampFetch(fetchedAt, fromCache)
	return doc, nil
}

func runMCPSuggestPrice(ctx context.Context, gateway port.PikGateway, in suggestPriceArgs) (domain.PriceSuggestion, error) {
	var cantons, cities []int
	if in.CantonID != 0 {
		cantons = []int{in.CantonID}
	}
	if in.CityID != 0 {
		cities = []int{in.CityID}
	}
	return service.SuggestListingPrice(ctx, gateway, service.PriceSuggestRequest{
		IDOrURL:       in.IDOrURL,
		Title:         in.Title,
		CategoryID:    in.CategoryID,
		BrandID:       in.BrandID,
		ModelID:       in.ModelID,
		State:         in.State,
		CantonIDs:     cantons,
		CityIDs:       cities,
		AttrSpecs:     in.Attrs,
		AreaM2:        in.AreaM2,
		AskingPrice:   in.AskingPrice,
		MaxCandidates: in.MaxCandidates,
		MaxPages:      in.MaxPages,
	})
}

func runMCPUserListings(ctx context.Context, gateway port.PikGateway, in userListingsArgs) (domain.SearchDocument, error) {
	dg, ok := gateway.(port.PikDiscoveryGateway)
	if !ok {
		return domain.SearchDocument{}, fmt.Errorf("gateway does not support seller listing lookup")
	}
	uname := strings.TrimSpace(in.Username)
	if uname == "" {
		return domain.SearchDocument{}, fmt.Errorf("username is required")
	}
	return fetchPagedListings(ctx, gateway, in.Page, in.AllPages, in.MaxPages, func(p int) (domain.SearchResult, error) {
		return dg.UserListings(ctx, uname, p)
	}, domain.FilterReport{Name: "seller", Value: uname, Kind: "username", Source: domain.FilterServer, Applied: true})
}

func isCompact(compactFlag *bool, full bool) bool {
	if full {
		return false
	}
	if compactFlag != nil {
		return *compactFlag
	}
	return true
}

func boolPtr(v bool) *bool { return &v }

func readOnlyAnnotations(title string) *mcpsdk.ToolAnnotations {
	return &mcpsdk.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}
}

func writeIdempotentAnnotations(title string) *mcpsdk.ToolAnnotations {
	return &mcpsdk.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}
}

func writeOnceAnnotations(title string) *mcpsdk.ToolAnnotations {
	return &mcpsdk.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   boolPtr(true),
	}
}

func destructiveAnnotations(title string) *mcpsdk.ToolAnnotations {
	return &mcpsdk.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(true),
	}
}

// formatToolError attaches actionable context for common PIK API failures
// so MCP clients and models know how to recover.
func formatToolError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, port.ErrElicitationDeclined) {
		return fmt.Errorf("[AUTH_CANCELLED] %w\n\n(Sign-in was cancelled. You can run `pik login` in a terminal anytime without restarting the MCP server, or configure PIK_TOKEN / PIK_USERNAME + PIK_PASSWORD.)", err)
	}
	if errors.Is(err, port.ErrUnauthorized) {
		return fmt.Errorf("[UNAUTHORIZED] %w\n\n(PIK authentication is required or the token was rejected. Run `pik login` in a terminal — no MCP server restart is required — or set PIK_TOKEN / PIK_USERNAME + PIK_PASSWORD.)", err)
	}
	if errors.Is(err, port.ErrValidation) {
		return fmt.Errorf("[VALIDATION_ERROR] %w\n\n(PIK rejected the request parameters; review the field error above.)", err)
	}
	if errors.Is(err, port.ErrBlocked) || errors.Is(err, port.ErrNotFound) {
		return fmt.Errorf("[LISTING_NOT_FOUND] %w\n\n(PIK returns 403/404 for endpoints requiring authentication or lacking permission, or for removed listings, so a 404 here may mean \"not allowed\" or \"removed\".)", err)
	}
	if errors.Is(err, port.ErrRateLimited) {
		var apiErr *port.APIError
		if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
			secs := int(math.Ceil(apiErr.RetryAfter.Seconds()))
			return fmt.Errorf("[RATE_LIMITED] {\"error\":\"RATE_LIMITED\",\"retry_after_seconds\":%d} %w\n\n(PIK rate limit cooldown active; wait %ds before retrying.)", secs, err, secs)
		}
		return fmt.Errorf("[RATE_LIMITED] %w\n\n(PIK rate-limited requests even after retries; wait briefly or reduce all_pages / concurrency.)", err)
	}
	var netErr net.Error
	if errors.Is(err, port.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return fmt.Errorf("[TIMEOUT] %w\n\n(PIK did not respond before the request timeout; try again, narrow the query, or increase the timeout.)", err)
	}
	return err
}

// ServerOptions configures optional MCP server capabilities.
type ServerOptions struct {
	// EnableWrites exposes seller write/mutation tools (CRUD, images, discounts,
	// sponsorship). When false, only read-only search, discovery, and account
	// inspection tools are registered.
	EnableWrites bool
}

// NewServer builds an MCP server exposing read-only search, discovery, and
// account inspection tools. Use NewServerWithOptions to enable seller writes.
func NewServer(gateway port.PikGateway) *mcpsdk.Server {
	return NewServerWithOptions(gateway, ServerOptions{})
}

// NewServerWithOptions builds an MCP server configured by opts.
func NewServerWithOptions(gateway port.PikGateway, opts ServerOptions) *mcpsdk.Server {
	server, _ := newServerWithHub(gateway, opts)
	return server
}

// newServerWithHub builds the server and also returns its watch subscription
// hub, so the background watch scheduler can notify subscribed sessions.
func newServerWithHub(gateway port.PikGateway, opts ServerOptions) (*mcpsdk.Server, *watchSubscriptionHub) {
	instructions := "Tools for searching, analyzing, and inspecting accounts on PIK marketplace.\n\n" +
		"Typical flows:\n" +
		"- Discover category IDs: start with suggest_category or find_category, or browse incrementally with list_categories(parent_id, max_depth) and inspect posting/filter rules via get_category.\n" +
		"- Discover brands/models/attributes & locations: list_brands / list_models / list_attributes, and list_locations / list_cities / get_city / list_countries.\n" +
		"- Search & browse: search_listings with category_id (leave keyword broad or empty in technical categories so poorly titled listings are not missed), location (city/canton name), seller_type ('shop'|'private'), and validated CODE:VALUE filters from list_attributes (e.g. 'gorivo:benzin;godiste:2008-2013'); list_user_listings for a seller's shop/profile; search_shops to find PIK Shops by name (and city); reveal_listing_phone (login) for one seller's phone number when the user wants to call; get_listing (accepts numeric ID or full PIK URL) for one listing; get_listings_batch to inspect up to 10 listings in parallel.\n" +
		"- Market analysis: compare_listings compares 2-10 listings side by side with diff flags and best-value callouts; find_deals benchmarks listings against category/condition medians (KM/m2 on real estate); find_similar locates comparable listings; suggest_listing_price recommends competitive and fast-sale asking prices for a draft/active listing ID or title+category+attrs.\n" +
		"- Saved watches: watch_list, watch_add (with optional min_discount % deal benchmarking and HTTPS webhooks), watch_update (in-place filter/threshold/webhook edits preserving seen state and history), watch_run (by name or all=true), watch_history (recorded listing price trajectory or watch market trend), watch_prune (compact old history with optional dry_run), and watch_remove.\n" +
		"- Authenticated account inspection: get_me (profile + PIK credit balance), list_my_listings (states: active, finished, inactive, expired, hidden), get_listing_limits, get_refresh_limits, list_notifications (account notifications; cursor-paginated via next_cursor), and get_sponsor_price (dry-run cost breakdown; triggers interactive MCP elicitation if supported, or uses auth.json / env credentials).\n" +
		"- Shipments: track_shipment by order_id or BH Post Express tracking_number; source 'olx_order' means posta.ba scans were unavailable and the OLX.ba order status is shown instead.\n" +
		"- Price offers (Ponude): OLX.ba attaches offers to a conversation; find the conversation_id with list_conversations, then list_offers.\n" +
		"- Auctions (Aukcije): list_auctions browses auctions with the olx.ba/aukcije filters; get_auction reads one auction's current bid, minimum next bid, end time and bid history (never cached); list_my_bids (login) lists auctions you bid on.\n" +
		"- Promotion history: list_promotions (state active|scheduled|finished) shows sponsorships already bought; it is read-only and spends no credits.\n"
	if opts.EnableWrites {
		instructions += "- Seller write flows (--enable-writes active): create_listing (starts in DRAFT) -> upload_listing_images -> publish_listing; lifecycle actions (finish_listing, hide_listing, unhide_listing, refresh_listing, delete_listing); discounts (set_discount where price is the NEW final price in KM for 3/7/30 days, finish_discount); sponsorship (always run get_sponsor_price first, then sponsor_listing with confirm=true).\n" +
			"- CRITICAL PIK API QUIRK: the first update_listing (PUT /listings/:id) on a DRAFT listing automatically publishes it to active (same as publish_listing). Warn the user before updating a draft!\n" +
			"- Safety guards: delete_listing, delete_listing_image, delete_notification, clear_read_notifications, and sponsor_listing (spends real PIK credits) are destructive and require confirm=true.\n" +
			"- Price offers: send_offer, accept_offer, and decline_offer are binding toward another OLX user and require confirm=true; always run list_offers first.\n" +
			"- Auction bids: place_bid is binding toward the seller and the first bid on an auction reserves a participation fee in PIK credits; it requires confirm=true. Always run get_auction first, show the user the listing, the amount and the fee, and bid only the exact amount the user approved. If a bid's outcome is unknown, check get_auction or list_my_bids before any retry.\n"
	} else {
		instructions += "- Write/mutation tools are disabled by default; start the server with `pik mcp --enable-writes` (or PIK_MCP_ENABLE_WRITES=1) to enable seller CRUD, image uploads, discounts, sponsorship, messaging, price offers, and auction bids.\n"
	}
	instructions += "\nAuthentication guidance:\n" +
		"- Public search and discovery tools work anonymously with zero setup.\n" +
		"- Never ask the user to paste their PIK password into chat; prefer MCP elicitation or running `pik login` in a terminal (takes effect immediately without restarting the MCP server).\n\n" +
		"Context efficiency:\n" +
		"- search_listings (default per_page=20), list_user_listings, list_my_listings, get_listing, list_cities, and list_categories return compact outputs by default; use fields (e.g. ['id','title','price','city']) to project specific fields, or full=true / max_depth=-1 when complete payloads are needed.\n\n" +
		"Defaults, freshness & source-of-truth conventions:\n" +
		"- All prices are in KM (BAM); SearchDocument and DetailDoc also include amount_eur (1 EUR = 1.95583 KM).\n" +
		"- AUTHORITATIVE SOURCE: get_listing (DetailDoc) is the source of truth over search_listings (SearchItem) for price, status, created_at, and attributes.\n" +
		"- Freshness: live search/detail tools bypass stale HTTP cache by default (fresh=true) and emit fetched_at, price.price_updated_at, created_at (never swapped with bumped_at/refreshed_at), and verified_active (false until detail is fetched).\n" +
		"- Pre-ranking workflow: (1) search_listings with budget/noise filters, (2) filter by refreshed_since/max_refresh_age_days or created_since/max_age_days, (3) verify shortlisted candidates via verify_details=true, get_listing, or compare_listings in the current session, (4) check price.confirmed, verified_active, and field_facts (missing='nije navedeno' vs structured_attribute vs description claims) before ranking.\n" +
		"- search_listings excludes sold/reserved listings (available_only=true) and deduplicates repeated ads (dedupe=true) by default.\n" +
		"- Active listings with status='active' are treated as available even when PIK emits available=false.\n" +
		"- PIK returns 403 or 404 for endpoints requiring authentication or removed listings, so a 404 does not always mean the resource never existed."

	subs := newWatchSubscriptionHub()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    "pik-mcp",
		Version: "0.1.0",
	}, &mcpsdk.ServerOptions{
		Instructions:       instructions,
		SubscribeHandler:   subs.subscribe,
		UnsubscribeHandler: subs.unsubscribe,
	})
	subs.attachServer(server)
	server.AddReceivingMiddleware(elicitTimeoutMiddleware(), queryLogMiddleware())
	server.AddSendingMiddleware(subs.sendingMiddleware())
	// Serialize heavy find_deals invocations (concurrency = 1) so parallel LLM
	// tool calls do not starve the global PIK rate limiter and hit timeouts.
	dealsSem := make(chan struct{}, 1)

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "search_listings",
		Title: "Search PIK listings",
		Description: `Search PIK listings and return a schema-v1 SearchDocument (compact by default: null fields and image URL arrays omitted unless full=true or fields includes 'images'). ` +
			`For best recall in technical categories (laptops, phones, cars), pass category_id first (from suggest_category, find_category, or list_categories) and leave keyword broad or empty so listings with incomplete titles are not missed. ` +
			`Supports multi-target filters (category_ids, brand_ids, model_ids, canton_ids, city_ids), OR-merged keywords (or_keywords or 'a | b' / 'a OR b' in keyword), category/location name resolution, seller_type ('all'|'shop'|'private'), discount filters (only_discounted, min_discount), delivery, min_photos, has_description, require (equipment), title_contains, exclude_sponsored, exclude_title, exclude_keywords, include_snippets=true, currency ('KM'|'EUR') & budget_eur (1 EUR = 1.95583 KM), aggregations (facets, price_stats, count_only, fast_count), and validated CODE:VALUE specs from list_attributes (e.g. gorivo:benzin;godiste:2008-2013). ` +
			`Available listings are returned by default (available_only=false includes sold/reserved, flagged in the row). ` +
			`Default per_page is 20 (40 when all_pages=true, hard cap max_pages=50); dedupe defaults on. ` +
			`Use fields=['id','title','price','year','km','city','description_snippet'] to project specific fields.`,
		Annotations: readOnlyAnnotations("Search PIK listings"),
		Meta:        uiToolMeta(searchGalleryUIURI),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in searchArgs) (*mcpsdk.CallToolResult, any, error) {
		ctx = withProgressReporter(ctx, newProgressReporter(req))
		doc, err := runMCPSearch(ctx, gateway, in)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		shaped, err := domain.ShapeSearchDocument(doc, domain.SplitFieldsSlice(in.Fields), isCompact(in.Compact, in.Full))
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		if thumbs := extractSearchThumbnails(doc); len(thumbs) > 0 {
			return &mcpsdk.CallToolResult{
				Meta: mcpsdk.Meta{"pik_thumbnails": thumbs},
			}, shaped, nil
		}
		return nil, shaped, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_listing",
		Title:       "Get listing detail",
		Description: "Return the authoritative live detail of one listing: all attributes with tri-state equipment values, cleaned plain-text description, price history/changes, field provenance (field_facts), fetched_at, seller, images and city. Accepts either numeric id or id_or_url (numeric ID or full PIK artikal URL including slugged URLs). Compact by default (omits seller medals and null fields); pass include_images=false to omit image URLs, full=true, or fields for specific shaping.",
		Annotations: readOnlyAnnotations("Get listing detail"),
		Meta:        uiToolMeta(listingGalleryUIURI),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in listingArgs) (*mcpsdk.CallToolResult, any, error) {
		doc, err := runMCPGetListing(ctx, gateway, in)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		includeImages := true
		if in.IncludeImages != nil {
			includeImages = *in.IncludeImages
		}
		shaped, err := domain.CompactDetailDocWithImages(doc, domain.SplitFieldsSlice(in.Fields), in.Full, includeImages)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, shaped, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_attributes",
		Title:       "List category attributes",
		Description: "List the validated filter attributes of a category: code, human name, type, allowed values or range. Use code:value with search_listings.attributes.",
		Annotations: readOnlyAnnotations("List category attributes"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in categoryArgs) (*mcpsdk.CallToolResult, []domain.AttributeDescriptor, error) {
		if in.CategoryID <= 0 {
			return nil, nil, fmt.Errorf("category_id must be a positive category ID from list_categories")
		}
		attrs, err := gateway.CategoryAttributes(ctx, in.CategoryID)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, domain.AttributeSetFor(in.CategoryID, attrs).Descriptors, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "list_categories",
		Title: "List PIK categories",
		Description: "List PIK categories with IDs for search_listings, wrapped in {\"categories\": [...], \"count\": N}. Defaults to max_depth=1 (top-level + direct children) to save context; " +
			"pass query to search categories by name (e.g. 'laptop'), parent_id to fetch direct children of a category, max_depth=0 for top-level only, or full=true (max_depth=-1) for the entire tree.",
		Annotations: readOnlyAnnotations("List PIK categories"),
		// Out is `any` for the recursive types (Category, Model): schema
		// inference panics on cycles, so the output schema is omitted instead.
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in listCategoriesArgs) (*mcpsdk.CallToolResult, any, error) {
		if q := strings.TrimSpace(in.Query); q != "" {
			if dg, ok := gateway.(port.PikDiscoveryGateway); ok {
				if matches, err := dg.FindCategories(ctx, q); err == nil {
					if matches == nil {
						matches = []domain.CategoryMatch{}
					}
					return nil, categoriesOutput{Categories: matches, Count: len(matches)}, nil
				}
			}
			cats, err := gateway.Categories(ctx)
			if err != nil {
				return nil, nil, formatToolError(err)
			}
			want := domain.NormaliseText(q)
			matches := []domain.CategoryMatch{}
			var walk func(list []domain.Category, path []string)
			walk = func(list []domain.Category, path []string) {
				for _, c := range list {
					curPath := append(append([]string(nil), path...), c.Name)
					if strings.Contains(domain.NormaliseText(c.Name), want) {
						matches = append(matches, domain.CategoryMatch{
							ID:   c.ID,
							Name: c.Name,
							Path: strings.Join(curPath, " > "),
						})
					}
					if len(c.SubCategories) > 0 {
						walk(c.SubCategories, curPath)
					}
				}
			}
			walk(cats, nil)
			return nil, categoriesOutput{Categories: matches, Count: len(matches)}, nil
		}
		if in.ParentID > 0 && !in.Full && (in.MaxDepth == nil || *in.MaxDepth <= 1) {
			if dg, ok := gateway.(port.PikDiscoveryGateway); ok {
				children, err := dg.CategoryChildren(ctx, in.ParentID)
				if err == nil {
					if children == nil {
						children = []domain.CategoryDetail{}
					}
					return nil, categoriesOutput{Categories: children, Count: len(children)}, nil
				}
			}
		}
		cats, err := gateway.Categories(ctx)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		depth := 1
		if in.Full {
			depth = -1
		} else if in.MaxDepth != nil {
			depth = *in.MaxDepth
		}
		pruned, ok := domain.PruneCategories(cats, in.ParentID, depth)
		if !ok {
			return nil, nil, fmt.Errorf("category_id %d not found", in.ParentID)
		}
		if pruned == nil {
			pruned = []domain.Category{}
		}
		return nil, categoriesOutput{Categories: pruned, Count: len(pruned)}, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "suggest_category",
		Title:       "Suggest categories by keyword",
		Description: "Suggest relevant PIK categories for a search keyword (e.g. 'audi', 'iphone', 'stan') without pulling the full category tree.",
		Annotations: readOnlyAnnotations("Suggest categories by keyword"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in suggestCategoryArgs) (*mcpsdk.CallToolResult, []domain.CategorySuggestion, error) {
		if strings.TrimSpace(in.Keyword) == "" {
			return nil, nil, fmt.Errorf("keyword must be non-empty")
		}
		dg, ok := gateway.(port.PikDiscoveryGateway)
		if !ok {
			return nil, nil, fmt.Errorf("gateway does not support category suggestions")
		}
		res, err := dg.SuggestCategories(ctx, in.Keyword)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, res, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "find_category",
		Title:       "Find categories by name",
		Description: "Find PIK categories matching a name and return {\"categories\": [...], \"count\": N} with IDs and full tree paths (e.g. 'Vozila > Automobili').",
		Annotations: readOnlyAnnotations("Find categories by name"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in findCategoryArgs) (*mcpsdk.CallToolResult, findCategoryOutput, error) {
		if strings.TrimSpace(in.Name) == "" {
			return nil, findCategoryOutput{}, fmt.Errorf("name must be non-empty")
		}
		dg, ok := gateway.(port.PikDiscoveryGateway)
		if !ok {
			return nil, findCategoryOutput{}, fmt.Errorf("gateway does not support category search")
		}
		res, err := dg.FindCategories(ctx, in.Name)
		if err != nil {
			return nil, findCategoryOutput{}, formatToolError(err)
		}
		if res == nil {
			res = []domain.CategoryMatch{}
		}
		return nil, findCategoryOutput{Categories: res, Count: len(res)}, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_category",
		Title:       "Get category metadata",
		Description: "Fetch metadata and listing rules for a single category (show_price, show_brand, brand_required, model_required, has_models, show_condition, shipping_available, listing_fee, base_listing_price).",
		Annotations: readOnlyAnnotations("Get category metadata"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in categoryArgs) (*mcpsdk.CallToolResult, domain.CategoryDetail, error) {
		if in.CategoryID <= 0 {
			return nil, domain.CategoryDetail{}, fmt.Errorf("category_id must be positive")
		}
		dg, ok := gateway.(port.PikDiscoveryGateway)
		if !ok {
			return nil, domain.CategoryDetail{}, fmt.Errorf("gateway does not support category metadata lookup")
		}
		cat, err := dg.Category(ctx, in.CategoryID)
		if err != nil {
			return nil, domain.CategoryDetail{}, formatToolError(err)
		}
		return nil, cat, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_locations",
		Title:       "List countries and cantons",
		Description: "List BiH entities/regions and their cantons with IDs, for use as canton_id in search_listings.",
		Annotations: readOnlyAnnotations("List countries and cantons"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, []domain.Country, error) {
		countries, err := gateway.Locations(ctx)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, countries, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_countries",
		Title:       "List countries",
		Description: "List all countries recognized by PIK with their IDs and ISO codes.",
		Annotations: readOnlyAnnotations("List countries"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ noArgs) (*mcpsdk.CallToolResult, []domain.Country, error) {
		dg, ok := gateway.(port.PikDiscoveryGateway)
		if !ok {
			return nil, nil, fmt.Errorf("gateway does not support country listing")
		}
		countries, err := dg.Countries(ctx)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, countries, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_cities",
		Title:       "List cities",
		Description: "List cities of a canton (when canton_id is given) or all cities (when canton_id is omitted). Compact by default (omits lat/lon coordinates); pass full=true to include coordinates.",
		Annotations: readOnlyAnnotations("List cities"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in listCitiesArgs) (*mcpsdk.CallToolResult, any, error) {
		var cities []domain.City
		if in.CantonID > 0 {
			c, err := gateway.Cities(ctx, in.CantonID)
			if err != nil {
				return nil, nil, formatToolError(err)
			}
			cities = c
		} else {
			countries, _, err := service.LoadCityHierarchy(ctx, gateway)
			if err != nil {
				return nil, nil, formatToolError(err)
			}
			for _, co := range countries {
				for _, ca := range co.Cantons {
					for _, city := range ca.Cities {
						if city.CantonID == 0 {
							city.CantonID = ca.ID
						}
						cities = append(cities, city)
					}
				}
			}
		}
		if isCompact(in.Compact, in.Full) {
			out := make([]domain.CompactCity, 0, len(cities))
			for _, c := range cities {
				out = append(out, c.Compact())
			}
			return nil, out, nil
		}
		return nil, cities, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_city",
		Title:       "Get city detail",
		Description: "Fetch detailed metadata for a single city ID (zip code, coordinates, canton_id, country_id).",
		Annotations: readOnlyAnnotations("Get city detail"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in cityArgs) (*mcpsdk.CallToolResult, domain.CityDetail, error) {
		if in.CityID <= 0 {
			return nil, domain.CityDetail{}, fmt.Errorf("city_id must be positive")
		}
		dg, ok := gateway.(port.PikDiscoveryGateway)
		if !ok {
			return nil, domain.CityDetail{}, fmt.Errorf("gateway does not support single-city lookup")
		}
		city, err := dg.City(ctx, in.CityID)
		if err != nil {
			return nil, domain.CityDetail{}, formatToolError(err)
		}
		return nil, city, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "list_brands",
		Title: "List category brands",
		Description: "List the brands of a category with IDs, for use as brand_id in search_listings. " +
			"Meta tells whether brand/model selection is required for the category.",
		Annotations: readOnlyAnnotations("List category brands"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in categoryArgs) (*mcpsdk.CallToolResult, brandsOutput, error) {
		brands, meta, err := gateway.Brands(ctx, in.CategoryID)
		if err != nil {
			return nil, brandsOutput{}, formatToolError(err)
		}
		return nil, brandsOutput{Brands: brands, Meta: meta}, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_models",
		Title:       "List brand models",
		Description: "List the models of a brand within a category with IDs, for use as model_id in search_listings.",
		Annotations: readOnlyAnnotations("List brand models"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in modelArgs) (*mcpsdk.CallToolResult, any, error) {
		models, err := gateway.Models(ctx, in.CategoryID, in.BrandID)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, models, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_user_listings",
		Title:       "List seller active listings",
		Description: "Browse all active listings of a seller or shop by username. Supports paging, fields projection, and compact/full shaping.",
		Annotations: readOnlyAnnotations("List seller active listings"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in userListingsArgs) (*mcpsdk.CallToolResult, any, error) {
		doc, err := runMCPUserListings(ctx, gateway, in)
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		shaped, err := domain.ShapeSearchDocument(doc, domain.SplitFieldsSlice(in.Fields), isCompact(in.Compact, in.Full))
		if err != nil {
			return nil, nil, formatToolError(err)
		}
		return nil, shaped, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "get_user_profile",
		Title:       "Get public seller/shop profile",
		Description: "Fetch the public profile of any PIK user or shop by username via GET /users/:username (no login required): shop package (Gold/Platinum), business details, medals, positive/negative ratings, average response time, and location.",
		Annotations: readOnlyAnnotations("Get public seller/shop profile"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in struct {
		Username string `json:"username" jsonschema:"PIK seller or shop username (numeric IDs return 404)"`
	}) (*mcpsdk.CallToolResult, domain.UserProfile, error) {
		pg, ok := port.AsPublicProfileGateway(gateway)
		if !ok {
			return nil, domain.UserProfile{}, formatToolError(fmt.Errorf("gateway does not support public user profile lookup"))
		}
		prof, err := pg.UserProfile(ctx, in.Username)
		if err != nil {
			return nil, domain.UserProfile{}, formatToolError(err)
		}
		return nil, prof, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "find_deals",
		Title: "Find below-market deals",
		Description: "Find listings priced significantly below the PIK market median. " +
			"For real-estate categories (auto or per_unit='m2'), benchmarks KM/m2 grouped by category and condition (stanje). " +
			"Heavy operation: runs sequentially (max 1 concurrent call) with an ~18s time budget and request caps (returns partial=true if cut short). " +
			"Do NOT call find_deals in parallel; combine filters or call sequentially.",
		Annotations: readOnlyAnnotations("Find below-market deals"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in dealsArgs) (*mcpsdk.CallToolResult, domain.DealsDocument, error) {
		select {
		case dealsSem <- struct{}{}:
			defer func() { <-dealsSem }()
		case <-ctx.Done():
			return nil, domain.DealsDocument{}, formatToolError(ctx.Err())
		}
		ctx = withProgressReporter(ctx, newProgressReporter(req))
		doc, err := runMCPDeals(ctx, gateway, in)
		if err != nil {
			return nil, domain.DealsDocument{}, formatToolError(err)
		}
		return nil, doc, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "find_similar",
		Title:       "Find similar listings",
		Description: "Find comparable listings matching a reference listing ID/URL or query description, with similarity scores and price stats.",
		Annotations: readOnlyAnnotations("Find similar listings"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in similarArgs) (*mcpsdk.CallToolResult, service.SimilarDocument, error) {
		doc, err := runMCPSimilar(ctx, gateway, in)
		if err != nil {
			return nil, service.SimilarDocument{}, formatToolError(err)
		}
		return nil, doc, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "suggest_listing_price",
		Title: "Suggest listing asking price",
		Description: "Benchmark a draft/active listing ID or title+category+attributes against live PIK market peers to compute " +
			"sample size, p25/median/p75 KM (and KM/m2 for real estate), recommended fast-sale and competitive asking prices, and seller price comparison.",
		Annotations: readOnlyAnnotations("Suggest listing asking price"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in suggestPriceArgs) (*mcpsdk.CallToolResult, domain.PriceSuggestion, error) {
		doc, err := runMCPSuggestPrice(ctx, gateway, in)
		if err != nil {
			return nil, domain.PriceSuggestion{}, formatToolError(err)
		}
		return nil, doc, nil
	})

	registerPrompts(server)
	registerUIResources(server)
	registerDataResources(server, gateway)
	registerBatchTools(server, gateway)
	registerCompareTools(server, gateway)
	registerWatchTools(server, gateway, subs)
	registerAccountReadTools(server, gateway)
	registerMessagingReadTools(server, gateway)
	registerFavoritesReadTools(server, gateway)
	registerNotificationsReadTools(server, gateway)
	registerReviewsReadTools(server, gateway)
	registerShopsReadTools(server, gateway)
	registerOrdersReadTools(server, gateway)
	registerTrackingReadTools(server, gateway)
	registerOffersReadTools(server, gateway)
	registerAuctionsReadTools(server, gateway)
	registerAnalyticsReadTools(server, gateway)
	registerPromotionsReadTools(server, gateway)
	if opts.EnableWrites {
		registerSellerWriteTools(server, gateway)
		registerMessagingWriteTools(server, gateway)
		registerConversationSaveWriteTools(server, gateway)
		registerFavoritesWriteTools(server, gateway)
		registerNotificationsWriteTools(server, gateway)
		registerOrdersWriteTools(server, gateway)
		registerOffersWriteTools(server, gateway)
		registerAuctionsWriteTools(server, gateway)
	}

	return server, subs
}
