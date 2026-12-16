package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type listPromotionsArgs struct {
	State string `json:"state,omitempty" jsonschema:"promotion state: 'active' (default), 'scheduled', or 'finished'"`
	Page  int    `json:"page,omitempty" jsonschema:"result page, 1-based (default 1, at most 10000)"`
}

func registerPromotionsReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "list_promotions",
		Title: "List OLX.ba promotions (sponsorships)",
		Description: "List the authenticated user's paid listing promotions (sponsorships, 'Promocije') in one state: " +
			"'active' (running now), 'scheduled' (bought, not started yet) or 'finished' (history). Read-only: it never buys, " +
			"renews or cancels a promotion and spends no credits; use get_sponsor_price / sponsor_listing for that. " +
			"Each item gives listing_id, listing_title, listing_url, tier (sponsorship type 0|1|2), days, refresh_every, " +
			"starts_at/ends_at (UTC RFC3339), credit_cost (KM) and auto_renewal; null means OLX.ba did not report it. " +
			"Pages hold whatever OLX.ba returns per page; has_more says whether to ask for page+1, and a page past the end " +
			"returns an empty list with a warning. A scheduled list that OLX.ba sends whole, without pagination metadata, " +
			"reports total = its length, last_page = 1 and per_page null; other lists without metadata keep null counts. Requires login.",
		Annotations: readOnlyAnnotations("List OLX.ba promotions (sponsorships)"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listPromotionsArgs) (*mcpsdk.CallToolResult, domain.PromotionsPage, error) {
		pg, ok := port.AsPromotionsGateway(gateway)
		if !ok {
			return nil, domain.PromotionsPage{}, fmt.Errorf("gateway does not support promotions")
		}
		state, err := domain.NormalizePromotionState(in.State)
		if err != nil {
			return nil, domain.PromotionsPage{}, err
		}
		page, err := domain.ValidatePromotionsPage(in.Page)
		if err != nil {
			return nil, domain.PromotionsPage{}, err
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.PromotionsPage, error) {
			return pg.ListPromotions(c, state, page)
		})
	})
}
