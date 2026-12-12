package mcp

import (
	"context"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

type searchShopsArgs struct {
	Query string `json:"query,omitempty" jsonschema:"shop name text to search for (required when city is set); omit to browse the unfiltered PIK Shops directory"`
	City  string `json:"city,omitempty" jsonschema:"optional city name (exact, e.g. 'Bijeljina') or numeric city ID to narrow a name search; ambiguous names return an error listing the matching city IDs"`
	Page  int    `json:"page,omitempty" jsonschema:"result page, 1-based (default 1, max 10000)"`
	Full  bool   `json:"full,omitempty" jsonschema:"include avatar and cover image URLs (omitted by default to save context)"`
}

type revealListingPhoneArgs struct {
	ListingID int    `json:"listing_id,omitempty" jsonschema:"listing ID whose seller's phone number to reveal"`
	IDOrURL   string `json:"id_or_url,omitempty" jsonschema:"alternative listing ID or OLX.ba listing URL"`
}

func (a revealListingPhoneArgs) resolveID() (int, error) {
	if a.ListingID > 0 {
		return a.ListingID, nil
	}
	if a.ListingID < 0 {
		return 0, fmt.Errorf("invalid listing_id %d: must be positive", a.ListingID)
	}
	if strings.TrimSpace(a.IDOrURL) != "" {
		return domain.ParseListingID(a.IDOrURL)
	}
	return 0, fmt.Errorf("listing_id or id_or_url is required")
}

func registerShopsReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "search_shops",
		Title: "Search the PIK Shops directory",
		Description: "Search OLX.ba PIK Shops (registered business sellers) by shop name, optionally narrowed to one city. " +
			"Returns each shop's username, profile URL, package (e.g. Platinum), active listing count and trust badges " +
			"(verified phone+email, verified address, registered merchant, years on PIK, completed deliveries). " +
			"PIK only filters shops by name and city: there is no canton or category filter, so search by a name fragment " +
			"(e.g. 'auto', 'alati') and use list_user_listings on a shop's username to see what it sells. " +
			"With no query it lists the unfiltered directory, whose order changes between calls and whose listing counts are unknown. " +
			"40 shops per search page. Public, no login needed.",
		Annotations: readOnlyAnnotations("Search the PIK Shops directory"),
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in searchShopsArgs) (*mcpsdk.CallToolResult, domain.ShopsPage, error) {
		res, err := service.SearchShops(ctx, gateway, in.Query, in.City, in.Page)
		if err != nil {
			return nil, domain.ShopsPage{}, formatToolError(err)
		}
		if !in.Full {
			for i := range res.Shops {
				res.Shops[i].Avatar = ""
				res.Shops[i].CoverImage = ""
			}
		}
		return nil, res, nil
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "reveal_listing_phone",
		Title: "Reveal a listing seller's phone number",
		Description: "Reveal the phone number of the seller of one OLX.ba listing, like pressing 'Prikaži broj' on the site. " +
			"Requires login (auth.json, env credentials or MCP elicitation). Sends nothing to the seller, but OLX.ba may record " +
			"that this account viewed the number, so call it only when the user wants to phone the seller. " +
			"status is 'available' with the number, 'hidden' when the seller turned phone display off (no request is made; " +
			"use OLX.ba messages instead), or 'unavailable' when PIK returns no number. One listing per call.",
		Annotations: readOnlyAnnotations("Reveal a listing seller's phone number"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in revealListingPhoneArgs) (*mcpsdk.CallToolResult, domain.ListingPhone, error) {
		id, err := in.resolveID()
		if err != nil {
			return nil, domain.ListingPhone{}, formatToolError(err)
		}
		pg, ok := port.AsPhoneGateway(gateway)
		if !ok {
			return nil, domain.ListingPhone{}, fmt.Errorf("gateway does not support phone reveal")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.ListingPhone, error) {
			return pg.RevealListingPhone(c, id)
		})
	})
}
