package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/in/mcp"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/version"
)

// CLI is the kong command tree (inbound adapter). Commands receive
// core ports by injection — they never construct adapters themselves.
type CLI struct {
	Profile     string           `name:"profile" env:"PIK_PROFILE" help:"Authentication profile name (default uses auth.json; named profiles use profiles/<name>.json)."`
	VersionFlag kong.VersionFlag `name:"version" help:"Print build version and exit."`

	Search        SearchCmd        `cmd:"" help:"Search listings."`
	Show          ShowCmd          `cmd:"" aliases:"listing,get" help:"Show the full detail of one or more listings (use --envelope for uniform JSON)."`
	Compare       CompareCmd       `cmd:"" help:"Compare 2 to 10 listings side by side."`
	Similar       SimilarCmd       `cmd:"" help:"Find and rank listings similar to a listing ID or URL."`
	Deals         DealsCmd         `cmd:"" help:"Find listings priced below the PIK market median."`
	Attributes    AttributesCmd    `cmd:"" help:"List validated filter attributes of a category."`
	Watch         WatchCmd         `cmd:"" help:"Save searches and emit new/price-changed/removed listings."`
	Categories    CategoriesCmd    `cmd:"" help:"List, search, or inspect categories."`
	Locations     LocationsCmd     `cmd:"" help:"List countries and their cantons."`
	Cities        CitiesCmd        `cmd:"" help:"List cities of a canton, all cities, or a city by ID."`
	Brands        BrandsCmd        `cmd:"" help:"List brands of a category."`
	Models        ModelsCmd        `cmd:"" help:"List models of a brand within a category."`
	Seller        SellerCmd        `cmd:"" help:"Browse active listings of a seller by username."`
	Shops         ShopsCmd         `cmd:"" help:"Search the PIK Shops directory by shop name and city."`
	Me            MeCmd            `cmd:"" help:"Show authenticated PIK user profile and credit balance."`
	MyListings    MyListingsCmd    `cmd:"" help:"List your own PIK listings across active, finished, inactive, expired, or hidden states."`
	Limits        LimitsCmd        `cmd:"" help:"Show posting segment quotas and ad-refresh limits."`
	Listings      ListingsCmd      `cmd:"" help:"Create, update, publish, manage images, discount, sponsor, or delete your listings."`
	Messages      MessagesCmd      `cmd:"" help:"List, read, and send OLX.ba direct messages."`
	Questions     QuestionsCmd     `cmd:"" help:"List, ask, and reply to public listing questions (pitanja)."`
	Favorites     FavoritesCmd     `cmd:"" help:"List, add, or remove your saved/favorite OLX.ba listings."`
	Following     FollowingCmd     `cmd:"" help:"List, follow, or unfollow OLX.ba sellers and shops."`
	Reviews       ReviewsCmd       `cmd:"" help:"List public seller and buyer reviews (dojmovi) for a PIK username."`
	Orders        OrdersCmd        `cmd:"" help:"List, inspect, accept, or cancel OLX Delivery (Brza dostava) orders."`
	Track         TrackCmd         `cmd:"" aliases:"shipment" help:"Track a shipment by OLX.ba order ID or BH Post Express tracking number."`
	Offers        OffersCmd        `cmd:"" help:"List, send, accept, or decline price offers (Ponude) in a conversation."`
	Auctions      AuctionsCmd      `cmd:"" aliases:"aukcije" help:"Browse auctions (Aukcije), inspect bids, list your bids, or place a binding bid."`
	Credits       CreditsCmd       `cmd:"" help:"Inspect PIK credit transaction history."`
	Promotions    PromotionsCmd    `cmd:"" help:"List your active, scheduled, or finished promotions (sponsorships)."`
	Notifications NotificationsCmd `cmd:"" help:"List, delete, or clear read OLX.ba account notifications (obavještenja)."`
	Login         LoginCmd         `cmd:"" help:"Sign in to PIK interactively (password, or --token for Google/Facebook accounts) and save the token to auth.json."`
	Logout        LogoutCmd        `cmd:"" help:"Sign out and remove the saved PIK token."`
	Auth          AuthCmd          `cmd:"" help:"Inspect PIK authentication status."`
	Completion    CompletionCmd    `cmd:"" help:"Generate shell completion scripts (bash, zsh, fish, powershell)."`
	Complete      CompleteCmd      `cmd:"" name:"__complete" hidden:"" passthrough:"" help:"Internal dynamic shell completion helper."`
	Version       VersionCmd       `cmd:"" help:"Print build version, commit, and build date."`
	Update        UpdateCmd        `cmd:"" help:"Check for updates or self-update the pik binary from GitHub Releases."`
	Mcp           mcp.McpCmd       `cmd:"" help:"Serve MCP (Model Context Protocol) over stdio for AI agents."`
}

// commands is the set of known subcommand names, used to detect when the
// first argument is a search keyword instead.
var commands = map[string]bool{
	"search": true, "show": true, "listing": true, "get": true, "compare": true, "similar": true, "deals": true, "attributes": true, "watch": true, "help": true,
	"categories": true, "locations": true,
	"cities": true, "brands": true, "models": true, "seller": true, "shops": true,
	"me": true, "my-listings": true, "limits": true, "listings": true,
	"messages": true, "questions": true, "favorites": true, "following": true, "reviews": true, "orders": true, "track": true, "shipment": true, "offers": true, "auctions": true, "aukcije": true, "credits": true, "promotions": true, "notifications": true,
	"login": true, "logout": true, "auth": true,
	"completion": true, "__complete": true,
	"version": true, "update": true,
	"mcp": true,
}

// defaultToSearch rewrites `pik <keyword> ...` to `pik search <keyword> ...`
// when the first argument is neither a flag nor a known command.
func defaultToSearch(args []string) []string {
	if len(args) < 2 {
		return args
	}
	if first := args[1]; strings.HasPrefix(first, "-") || commands[first] {
		return args
	}
	return append([]string{args[0], "search"}, args[1:]...)
}

// normalizeArgs keeps the documented spellings working with kong's bool
// parser: --dedupe=off / --dedupe=on become --no-dedupe / --dedupe.
func normalizeArgs(args []string) []string {
	if len(args) > 1 && args[1] == "__complete" {
		return args
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		// `watch add --search "-c 18 ..."` would otherwise look like flags.
		if a == "--search" && i+1 < len(args) && strings.HasPrefix(args[i+1], "-") {
			out = append(out, "--search="+args[i+1])
			i++
			continue
		}
		switch strings.ToLower(a) {
		case "--dedupe=off", "--dedupe=false", "--dedupe=no", "--dedupe=0":
			out = append(out, "--no-dedupe")
		case "--dedupe=on", "--dedupe=true", "--dedupe=yes", "--dedupe=1":
			out = append(out, "--dedupe")
		default:
			out = append(out, a)
		}
	}
	return out
}

// Run parses args and executes the matched command. Returns process exit code.
func Run(ctx context.Context, args []string, gateway port.PikGateway, out io.Writer) int {
	if len(args) == 2 && args[1] == "--version" {
		if _, err := fmt.Fprintln(out, version.String()); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}

	var cli CLI
	parser, err := kong.New(&cli,
		kong.Name("pik"),
		kong.Description("PIK CLI — search listings from the terminal.\n\n`pik <keyword>` is shorthand for `pik search <keyword>`."),
		kong.UsageOnError(),
		kong.Vars{"version": version.String()},
		kong.Writers(out, os.Stderr),
		kong.BindTo(gateway, (*port.PikGateway)(nil)),
		kong.BindTo(out, (*io.Writer)(nil)),
		kong.BindTo(ctx, (*context.Context)(nil)),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if len(args) <= 1 {
		kctx, err := kong.Trace(parser, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if err := kctx.PrintUsage(false); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}
	kctx, err := parser.Parse(normalizeArgs(defaultToSearch(args))[1:])
	parser.FatalIfErrorf(err)
	if cli.Profile != "" {
		if err := port.ConfigureProfile(gateway, cli.Profile); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
	}
	if err := kctx.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
