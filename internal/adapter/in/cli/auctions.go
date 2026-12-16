package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// auctionNow is the clock `pik auctions bid` checks an auction's end against.
var auctionNow = time.Now

// AuctionsCmd groups OLX.ba auction ("Aukcije") subcommands
// (`pik auctions list|show|my-bids|bid`).
type AuctionsCmd struct {
	List   AuctionsListCmd   `cmd:"" aliases:"ls" default:"withargs" help:"List auctions with the olx.ba/aukcije filters."`
	Show   AuctionsShowCmd   `cmd:"" aliases:"get" help:"Show one auction's current bid, end time and bid history."`
	MyBids AuctionsMyBidsCmd `cmd:"" name:"my-bids" help:"List the auctions you have bid on (requires login)."`
	Bid    AuctionsBidCmd    `cmd:"" help:"Place a binding bid on an auction (requires --yes)."`
}

func auctionsGateway(gateway port.PikGateway) (port.PikAuctionsGateway, error) {
	ag, ok := port.AsAuctionsGateway(gateway)
	if !ok {
		return nil, fmt.Errorf("gateway does not support auctions")
	}
	return ag, nil
}

// AuctionsListCmd lists auctions.
type AuctionsListCmd struct {
	HTTPFlags  `embed:""`
	CategoryID int  `name:"category" short:"c" help:"Only auctions in this category ID."`
	HasBids    bool `name:"has-bids" help:"Only auctions with at least one bid."`
	NoBids     bool `name:"no-bids" help:"Only auctions without bids."`
	ReserveMet bool `name:"reserve-met" help:"Only auctions whose hidden minimum price is reached."`
	BuyNow     bool `name:"buy-now" help:"Only auctions that still offer a buy-now price."`
	Upcoming   bool `name:"upcoming" help:"Only auctions that have not started yet."`
	Newest     bool `name:"newest" help:"Newest auctions first."`
	Page       int  `name:"page" default:"1" help:"Result page (1-based)."`
	JSON       bool `name:"json" help:"Emit JSON output."`
	JSONL      bool `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one auction per line)."`
}

func (c *AuctionsListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if c.HasBids && c.NoBids {
		return fmt.Errorf("--has-bids and --no-bids cannot be combined")
	}
	q := domain.AuctionSearchQuery{Page: c.Page, CategoryID: c.CategoryID, ReserveMet: c.ReserveMet, BuyNow: c.BuyNow, Upcoming: c.Upcoming, Newest: c.Newest}
	if c.HasBids || c.NoBids {
		v := c.HasBids
		q.HasBids = &v
	}
	if _, err := domain.NormalizeAuctionSearch(q); err != nil {
		return err
	}
	port.Configure(gateway, c.HTTPFlags.options())
	ag, err := auctionsGateway(gateway)
	if err != nil {
		return err
	}
	res, err := ag.SearchAuctions(ctx, q)
	if err != nil {
		return err
	}
	if c.JSONL {
		return writeJSONLines(out, res.Auctions)
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	printAuctionWarnings(out, res.Warnings)
	if len(res.Auctions) == 0 {
		fmt.Fprintln(out, "No auctions found.")
		return nil
	}
	for _, a := range res.Auctions {
		fmt.Fprintln(out, formatAuctionLine(a))
	}
	if res.LastPage != nil && res.Page < *res.LastPage {
		fmt.Fprintf(out, "Page %d of %d; use --page %d for more.\n", res.Page, *res.LastPage, res.Page+1)
	}
	return nil
}

func auctionKM(v *float64) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprintf("%.2f KM", *v)
}

func formatAuctionLine(a domain.Auction) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d", a.ListingID)
	if a.Title != "" {
		fmt.Fprintf(&b, " %s", a.Title)
	}
	if a.CurrentBid != nil {
		fmt.Fprintf(&b, "  current %s", auctionKM(a.CurrentBid))
	} else if a.StartPrice != nil {
		fmt.Fprintf(&b, "  starts at %s", auctionKM(a.StartPrice))
	}
	if a.BidCount != nil {
		fmt.Fprintf(&b, "  %d bids", *a.BidCount)
	}
	if a.BuyNowPrice != nil {
		fmt.Fprintf(&b, "  buy now %s", auctionKM(a.BuyNowPrice))
	}
	if a.ReserveMet != nil && *a.ReserveMet {
		b.WriteString("  reserve met")
	}
	if a.Status != "" && a.Status != domain.AuctionStatusActive {
		fmt.Fprintf(&b, "  [%s]", a.Status)
	}
	if a.EndsAt != "" {
		fmt.Fprintf(&b, "  ends %s", a.EndsAt)
	}
	return b.String()
}

func printAuctionWarnings(out io.Writer, warnings []string) {
	for _, w := range warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}
}

// AuctionsShowCmd shows one auction.
type AuctionsShowCmd struct {
	HTTPFlags `embed:""`
	Listing   string `arg:"" name:"listing" help:"Auction listing ID or OLX.ba URL."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
}

func (c *AuctionsShowCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	id, err := domain.ParseListingID(c.Listing)
	if err != nil {
		return err
	}
	port.Configure(gateway, c.HTTPFlags.options())
	ag, err := auctionsGateway(gateway)
	if err != nil {
		return err
	}
	a, err := ag.GetAuction(ctx, id)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, a)
	}
	printAuctionWarnings(out, a.Warnings)
	fmt.Fprintln(out, formatAuctionLine(a))
	if a.MinNextBid != nil {
		fmt.Fprintf(out, "  minimum next bid: %s\n", auctionKM(a.MinNextBid))
	}
	if a.BidderCount != nil || a.WatcherCount != nil {
		fmt.Fprintf(out, "  bidders: %s, watching: %s\n", auctionCount(a.BidderCount), auctionCount(a.WatcherCount))
	}
	if a.ParticipationCredits != nil {
		fmt.Fprintf(out, "  participation fee: %d credits (reserved by your first bid, refunded if you do not win)\n", *a.ParticipationCredits)
	}
	if len(a.Bids) > 0 {
		fmt.Fprintln(out, "  bid history:")
		for _, bid := range a.Bids {
			line := "    " + auctionKM(bid.Amount)
			if bid.Bidder != "" {
				line += "  " + bid.Bidder
			}
			if bid.Mine != nil && *bid.Mine {
				line += "  (you)"
			}
			if bid.CreatedAt != "" {
				line += "  " + bid.CreatedAt
			}
			fmt.Fprintln(out, line)
		}
	}
	return nil
}

func auctionCount(n *int) string {
	if n == nil {
		return "?"
	}
	return fmt.Sprintf("%d", *n)
}

// AuctionsMyBidsCmd lists the user's bids.
type AuctionsMyBidsCmd struct {
	HTTPFlags `embed:""`
	Page      int  `name:"page" default:"1" help:"Result page (1-based)."`
	JSON      bool `name:"json" help:"Emit JSON output."`
	JSONL     bool `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one bid per line)."`
}

func (c *AuctionsMyBidsCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if c.Page < 0 {
		return fmt.Errorf("page must not be negative")
	}
	port.Configure(gateway, c.HTTPFlags.options())
	ag, err := auctionsGateway(gateway)
	if err != nil {
		return err
	}
	res, err := ag.ListMyBids(ctx, c.Page)
	if err != nil {
		return err
	}
	if c.JSONL {
		return writeJSONLines(out, res.Bids)
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	printAuctionWarnings(out, res.Warnings)
	if len(res.Bids) == 0 {
		fmt.Fprintln(out, "You have no auction bids.")
		return nil
	}
	for _, b := range res.Bids {
		line := fmt.Sprintf("#%d", b.ListingID)
		if b.Title != "" {
			line += " " + b.Title
		}
		line += fmt.Sprintf("  your bid %s  current %s", auctionKM(b.MyBid), auctionKM(b.CurrentBid))
		if b.Leading != nil {
			if *b.Leading {
				line += "  leading"
			} else {
				line += "  outbid"
			}
		}
		if b.Status != "" {
			line += "  [" + b.Status + "]"
		}
		if b.EndsAt != "" {
			line += "  ends " + b.EndsAt
		}
		fmt.Fprintln(out, line)
	}
	return nil
}

// AuctionsBidCmd places a binding bid.
type AuctionsBidCmd struct {
	HTTPFlags `embed:""`
	Listing   string  `arg:"" name:"listing" help:"Auction listing ID or OLX.ba URL."`
	Amount    float64 `name:"amount" required:"" help:"Bid in KM (at least the minimum next bid)."`
	Yes       bool    `name:"yes" short:"y" help:"Confirm this binding bid (the first bid on an auction also reserves the participation fee in PIK credits)."`
	JSON      bool    `name:"json" help:"Emit JSON output."`
}

func (c *AuctionsBidCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	id, err := domain.ParseListingID(c.Listing)
	if err != nil {
		return err
	}
	input := domain.PlaceBidInput{ListingID: id, Amount: c.Amount}
	if err := input.Validate(); err != nil {
		return err
	}
	if !c.Yes {
		return fmt.Errorf("refusing to place a binding %.2f KM bid on auction #%d without --yes confirmation (the first bid also reserves the participation fee in PIK credits)", c.Amount, id)
	}
	port.Configure(gateway, c.HTTPFlags.options())
	ag, err := auctionsGateway(gateway)
	if err != nil {
		return err
	}
	state, err := ag.GetAuction(ctx, id)
	if err != nil {
		return fmt.Errorf("checking auction #%d before bidding: %w", id, err)
	}
	if err := input.CheckAgainst(state, auctionNow()); err != nil {
		return err
	}
	res, err := ag.PlaceBid(ctx, input)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	fmt.Fprintf(out, "Placed a %.2f KM bid on auction #%d", res.Amount, res.ListingID)
	if res.Message != "" {
		fmt.Fprintf(out, " (%s)", res.Message)
	}
	fmt.Fprintln(out)
	if res.Auction != nil {
		fmt.Fprintln(out, "  "+formatAuctionLine(*res.Auction))
	}
	return nil
}
