package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// PromotionsCmd groups read-only sponsorship history commands
// (`pik promotions list`). Buying a promotion stays under
// `pik listings sponsor`.
type PromotionsCmd struct {
	List PromotionsListCmd `cmd:"" aliases:"ls" default:"withargs" help:"List your active, scheduled, or finished promotions (sponsorships)."`
}

// PromotionsListCmd lists one page of the authenticated user's promotions.
type PromotionsListCmd struct {
	HTTPFlags `embed:""`
	State     string `name:"state" default:"active" help:"Promotion state: active, scheduled, or finished."`
	Page      int    `name:"page" default:"1" help:"Result page (1-based, at most 10000)."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
	JSONL     bool   `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one promotion per line)."`
}

func (c *PromotionsListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	pg, ok := port.AsPromotionsGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support promotions")
	}
	state, err := domain.NormalizePromotionState(c.State)
	if err != nil {
		return err
	}
	page, err := domain.ValidatePromotionsPage(c.Page)
	if err != nil {
		return err
	}
	res, err := pg.ListPromotions(ctx, state, page)
	if err != nil {
		return err
	}
	if c.JSONL {
		return writeJSONLines(out, res.Promotions)
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if res.Warning != "" {
		fmt.Fprintln(out, res.Warning)
	}
	if len(res.Promotions) == 0 {
		fmt.Fprintf(out, "No %s promotions found.\n", res.State)
		return nil
	}
	header := fmt.Sprintf("%s promotions (page %d", strings.ToUpper(res.State[:1])+res.State[1:], res.Page)
	if res.LastPage != nil {
		header += "/" + strconv.Itoa(*res.LastPage)
	}
	if res.Total != nil {
		header += fmt.Sprintf(", total %d", *res.Total)
	}
	fmt.Fprintln(out, header+"):")
	for _, p := range res.Promotions {
		parts := []string{}
		if p.ListingID != nil {
			parts = append(parts, "#"+strconv.Itoa(*p.ListingID))
		}
		if p.ListingTitle != "" {
			parts = append(parts, p.ListingTitle)
		}
		if p.Tier != nil {
			tier := "type " + strconv.Itoa(*p.Tier)
			if p.TierLabel != "" {
				tier += " (" + p.TierLabel + ")"
			}
			parts = append(parts, tier)
		}
		if p.Days != nil {
			parts = append(parts, strconv.Itoa(*p.Days)+" days")
		}
		if p.StartsAt != "" {
			parts = append(parts, "from "+p.StartsAt)
		}
		if p.EndsAt != "" {
			parts = append(parts, "until "+p.EndsAt)
		}
		if p.CreditCost != nil {
			parts = append(parts, strconv.FormatFloat(*p.CreditCost, 'f', 2, 64)+" KM")
		}
		if p.AutoRenewal != nil && *p.AutoRenewal {
			parts = append(parts, "auto-renew")
		}
		fmt.Fprintln(out, "- "+strings.Join(parts, " | "))
	}
	if res.HasMore {
		fmt.Fprintf(out, "More: --page %d\n", res.Page+1)
	}
	return nil
}
