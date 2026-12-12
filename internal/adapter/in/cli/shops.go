package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// ShopsCmd groups PIK Shops directory commands (`pik shops search`).
type ShopsCmd struct {
	Search ShopsSearchCmd `cmd:"" aliases:"find,ls" default:"withargs" help:"Search PIK Shops by name, optionally in one city, or browse the directory."`
}

// ShopsSearchCmd searches PIK Shops by name (GET /shops/search) or lists the
// unfiltered directory (GET /shops) when no name is given.
type ShopsSearchCmd struct {
	HTTPFlags `embed:""`
	Query     []string `arg:"" optional:"" name:"query" help:"Shop name text (required with --city)."`
	City      string   `name:"city" help:"City name or ID to narrow a name search to."`
	Page      int      `name:"page" default:"1" help:"Result page (1-based, at most 10000)."`
	JSON      bool     `name:"json" help:"Emit JSON output."`
	JSONL     bool     `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one shop per line)."`
}

func (c *ShopsSearchCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	res, err := service.SearchShops(ctx, gateway, strings.Join(c.Query, " "), c.City, c.Page)
	if err != nil {
		return err
	}
	if c.JSONL {
		return writeJSONLines(out, res.Shops)
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	writeShopsPage(out, res)
	return nil
}

func writeShopsPage(out io.Writer, res domain.ShopsPage) {
	if res.Warning != "" {
		fmt.Fprintln(out, "Note: "+res.Warning)
	}
	if len(res.Shops) == 0 {
		if res.Query != "" {
			fmt.Fprintf(out, "No PIK Shops match %q.\n", res.Query)
		} else {
			fmt.Fprintln(out, "No PIK Shops on this page.")
		}
		return
	}
	header := "PIK Shops"
	if res.Query != "" {
		header += fmt.Sprintf(" matching %q", res.Query)
	}
	if res.City != "" {
		header += " in " + res.City
	} else if res.CityID != nil {
		header += " in city " + strconv.Itoa(*res.CityID)
	}
	header += fmt.Sprintf(" (page %d", res.Page)
	if res.LastPage != nil {
		header += "/" + strconv.Itoa(*res.LastPage)
	}
	if res.Total != nil {
		header += fmt.Sprintf(", total %d", *res.Total)
	}
	fmt.Fprintln(out, header+"):")
	for _, s := range res.Shops {
		parts := []string{s.Username}
		if s.Package != "" {
			parts = append(parts, s.Package)
		}
		if s.ListingCount != nil {
			parts = append(parts, strconv.Itoa(*s.ListingCount)+" listings")
		}
		var badges []string
		if s.PhoneEmailVerified != nil && *s.PhoneEmailVerified {
			badges = append(badges, "verified phone+email")
		}
		if s.AddressVerified != nil && *s.AddressVerified {
			badges = append(badges, "verified address")
		}
		if s.RegisteredMerchant != nil && *s.RegisteredMerchant {
			badges = append(badges, "registered merchant")
		}
		if s.YearsOnPik != nil {
			badges = append(badges, strconv.Itoa(*s.YearsOnPik)+"y on PIK")
		}
		if len(badges) > 0 {
			parts = append(parts, strings.Join(badges, ", "))
		}
		parts = append(parts, s.ProfileURL)
		fmt.Fprintln(out, "- "+strings.Join(parts, " | "))
	}
	if res.HasMore {
		fmt.Fprintf(out, "More: --page %d\n", res.Page+1)
	}
}

// runListingPhone implements `pik show <id> --phone`.
func runListingPhone(ctx context.Context, gateway port.PikGateway, ids []int, asJSON bool, out io.Writer) error {
	pg, ok := port.AsPhoneGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support phone reveal")
	}
	if len(ids) != 1 {
		return fmt.Errorf("--phone takes exactly one listing ID, got %d", len(ids))
	}
	res, err := pg.RevealListingPhone(ctx, ids[0])
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONLine(out, res)
	}
	seller := res.SellerUsername
	if seller == "" {
		seller = "the seller"
	}
	if res.Status == domain.PhoneStatusAvailable {
		fmt.Fprintf(out, "Phone of %s (listing %d): %s\n", seller, res.ListingID, res.Phone)
		return nil
	}
	fmt.Fprintf(out, "No phone number for %s (listing %d): %s\n", seller, res.ListingID, res.Message)
	return nil
}
