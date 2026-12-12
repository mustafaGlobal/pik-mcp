package cli

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/alecthomas/kong"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// WatchCmd manages saved searches and emits new/price-changed/removed items.
type WatchCmd struct {
	Add     WatchAddCmd     `cmd:"" help:"Save a named search."`
	Run     WatchRunCmd     `cmd:"" help:"Run saved search(es) and emit changes since the last run."`
	List    WatchListCmd    `cmd:"" help:"List saved searches."`
	Rm      WatchRmCmd      `cmd:"" aliases:"remove" help:"Remove a saved search."`
	History WatchHistoryCmd `cmd:"" help:"Show recorded price history for a listing ID/URL or market trend for a saved watch."`
	Prune   WatchPruneCmd   `cmd:"" help:"Prune watch price history records older than a duration."`
	Service WatchServiceCmd `cmd:"" help:"Manage a background user service (systemd / launchd / Task Scheduler) for running watches periodically."`
}

type WatchAddCmd struct {
	OutputFlags `embed:""`
	Name        string  `arg:"" help:"Watch name."`
	Search      string  `name:"search" required:"" help:"Search flags, e.g. \"-c 18 --canton 3 --price-to 9780 --fuel benzin\"."`
	MinDiscount float64 `name:"min-discount" help:"Optional deal benchmark threshold (%) to flag new/price-dropped listings below market median."`
	Force       bool    `name:"force" help:"Overwrite an existing watch."`
}

func (c *WatchAddCmd) Run(_ context.Context, _ port.PikGateway, out io.Writer) error {
	if _, err := parseSearchFlags(c.Search); err != nil {
		return fmt.Errorf("invalid --search: %w", err)
	}
	store, err := service.DefaultWatchStore()
	if err != nil {
		return err
	}
	entry, err := store.Add(service.WatchAddOptions{
		Name:        c.Name,
		Search:      c.Search,
		MinDiscount: c.MinDiscount,
		Force:       c.Force,
	})
	if err != nil {
		return err
	}
	if inferFormat(c.OutputFlags) != "txt" {
		t, err := openOutput(c.OutputFlags, out)
		if err != nil {
			return err
		}
		defer t.close()
		if err := rejectTabular(t, "pik watch add"); err != nil {
			return err
		}
		return writeJSONDoc(t.w, entry.ToInfo(), t.format == "json")
	}
	fmt.Fprintf(out, "saved watch %s\n", entry.Name)
	return nil
}

type WatchRunCmd struct {
	OutputFlags   `embed:""`
	HTTPFlags     `embed:""`
	Name          string        `arg:"" optional:"" help:"Watch name (omit when using --all)."`
	All           bool          `name:"all" help:"Evaluate all saved watches in one paced pass (sharing HTTP cache and rate limiter)."`
	Interval      time.Duration `name:"interval" help:"Poll continuously on this interval (e.g. 15m) until SIGINT/SIGTERM."`
	MinDiscount   *float64      `name:"min-discount" help:"Override deal benchmark threshold (%) for this run."`
	Notify        bool          `name:"notify" help:"Print one plain line per event (suitable for cron/shell hooks)."`
	Webhook       []string      `name:"webhook" help:"POST new and price_drop events to webhook URL (supports JSON, ntfy, Discord, Telegram; repeatable)."`
	WebhookFormat string        `name:"webhook-format" default:"auto" enum:"auto,json,ntfy,discord,telegram" help:"Webhook payload template: auto, json, ntfy, discord, or telegram."`
	Exec          string        `name:"exec" help:"Execute shell command per new/price_drop event (receives PIK_* env vars and JSON on stdin)."`
	Desktop       bool          `name:"desktop" aliases:"notify-desktop" help:"Send desktop notification via notify-send on new/price_drop events."`

	// sinkOverrides allows tests to inject mock HTTP/exec/desktop sinks.
	sinkOverrides *service.AlertSinkConfig
}

func (c *WatchRunCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	name := strings.TrimSpace(c.Name)
	if !c.All && name == "" {
		return fmt.Errorf("watch name is required (or pass --all to run all saved watches)")
	}
	if c.All && name != "" {
		return fmt.Errorf("cannot specify both a watch name and --all")
	}
	if c.Interval < 0 {
		return fmt.Errorf("--interval must be positive")
	}
	if c.MinDiscount != nil && (*c.MinDiscount < 0 || *c.MinDiscount >= 100) {
		return fmt.Errorf("--min-discount must be between 0 and 99")
	}

	store, err := service.DefaultWatchStore()
	if err != nil {
		return err
	}

	httpOpts := c.HTTPFlags.options()
	if c.Interval > 0 && !httpOpts.NoCache && !httpOpts.Offline && httpOpts.CacheTTL >= c.Interval {
		// Ensure subsequent polling ticks fetch fresh search pages rather than
		// hitting the default 15m cache, while still sharing cache within a pass.
		ttl := c.Interval / 2
		if ttl < time.Second {
			ttl = time.Second
		}
		httpOpts.CacheTTL = ttl
	}
	port.Configure(gateway, httpOpts)

	runCtx := ctx
	var stopSignal context.CancelFunc
	if c.Interval > 0 {
		runCtx, stopSignal = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stopSignal()
	}

	sinkCfg := service.AlertSinkConfig{
		Webhooks:      c.Webhook,
		WebhookFormat: c.WebhookFormat,
		ExecCmd:       c.Exec,
		Desktop:       c.Desktop,
	}
	if c.sinkOverrides != nil {
		if c.sinkOverrides.HTTPClient != nil {
			sinkCfg.HTTPClient = c.sinkOverrides.HTTPClient
		}
		if c.sinkOverrides.ExecRunner != nil {
			sinkCfg.ExecRunner = c.sinkOverrides.ExecRunner
		}
		if c.sinkOverrides.DesktopNotifier != nil {
			sinkCfg.DesktopNotifier = c.sinkOverrides.DesktopNotifier
		}
	}

	runOpts := service.WatchRunOptions{
		MinDiscount:  c.MinDiscount,
		SearchRunner: c.cliSearchRunner(),
		Verbose:      c.Verbose,
	}

	runPass := func() error {
		if c.All {
			res, err := service.RunAllWatches(runCtx, gateway, store, runOpts)
			if err != nil {
				return err
			}
			for _, werr := range res.Errors {
				fmt.Fprintf(os.Stderr, "watch %s error: %s\n", werr.Watch, werr.Error)
			}
			if err := c.renderAll(out, res); err != nil {
				return err
			}
			for _, wres := range res.Watches {
				for _, serr := range service.DispatchWatchAlerts(runCtx, wres.Watch, wres.Events, sinkCfg) {
					fmt.Fprintf(os.Stderr, "alert warning (%s): %v\n", wres.Watch, serr)
				}
			}
			return nil
		}

		res, err := service.RunWatch(runCtx, gateway, store, name, runOpts)
		if err != nil {
			return err
		}
		if err := c.renderSingle(out, res); err != nil {
			return err
		}
		for _, serr := range service.DispatchWatchAlerts(runCtx, res.Watch, res.Events, sinkCfg) {
			fmt.Fprintf(os.Stderr, "alert warning (%s): %v\n", res.Watch, serr)
		}
		return nil
	}

	if c.Interval <= 0 {
		return runPass()
	}

	if err := runPass(); err != nil && runCtx.Err() == nil {
		return err
	}
	ticker := time.NewTicker(c.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-ticker.C:
			if err := runPass(); err != nil {
				if runCtx.Err() != nil {
					return nil
				}
				fmt.Fprintf(os.Stderr, "watch pass error: %v\n", err)
			}
		}
	}
}

func (c *WatchRunCmd) cliSearchRunner() service.WatchSearchFunc {
	return func(ctx context.Context, gateway port.PikGateway, entry *domain.WatchEntry) ([]domain.Ad, error) {
		cmd, err := parseSearchFlags(entry.Search)
		if err != nil {
			return nil, fmt.Errorf("watch %q has invalid search: %w", entry.Name, err)
		}
		var ads []domain.Ad
		cmd.OutputFlags = OutputFlags{JSON: true, Quiet: c.Quiet}
		cmd.HTTPFlags = c.HTTPFlags
		cmd.All = true
		cmd.Dedupe = true
		cmd.ShowDuplicates = false
		cmd.skipConfigure = true
		cmd.collectedAds = &ads
		if err := cmd.Run(ctx, gateway, io.Discard); err != nil {
			return nil, err
		}
		return ads, nil
	}
}

func (c *WatchRunCmd) isStructuredOutput() bool {
	return c.JSON || c.JSONL || c.Format == "json" || c.Format == "jsonl" || c.Out != ""
}

func (c *WatchRunCmd) renderSingle(out io.Writer, res domain.WatchRunResult) error {
	if c.isStructuredOutput() {
		target, err := openOutput(c.OutputFlags, out)
		if err != nil {
			return err
		}
		defer target.close()
		if err := rejectTabular(target, "pik watch run"); err != nil {
			return err
		}
		if len(res.Events) == 0 && target.format == "jsonl" {
			return nil
		}
		if target.format == "jsonl" {
			for _, e := range res.Events {
				if err := writeJSONDoc(target.w, e, false); err != nil {
					return err
				}
			}
			return nil
		}
		return writeJSONDoc(target.w, res, true)
	}

	c.renderHumanEvents(out, res.Events)
	if len(res.Events) == 0 {
		fmt.Fprintf(out, "%s: no changes\n", res.Watch)
	}
	return nil
}

func (c *WatchRunCmd) renderAll(out io.Writer, res domain.WatchRunAllResult) error {
	if c.isStructuredOutput() {
		target, err := openOutput(c.OutputFlags, out)
		if err != nil {
			return err
		}
		defer target.close()
		if err := rejectTabular(target, "pik watch run"); err != nil {
			return err
		}
		if target.format == "jsonl" {
			for _, e := range res.Events {
				if err := writeJSONDoc(target.w, e, false); err != nil {
					return err
				}
			}
			return nil
		}
		return writeJSONDoc(target.w, res, true)
	}

	if len(res.Watches) == 0 && len(res.Errors) == 0 {
		fmt.Fprintln(out, "no saved watches")
		return nil
	}
	for _, w := range res.Watches {
		if len(w.Events) == 0 {
			fmt.Fprintf(out, "%s: no changes\n", w.Watch)
			continue
		}
		if !c.Notify {
			fmt.Fprintf(out, "== %s (%d events) ==\n", w.Watch, len(w.Events))
		}
		c.renderHumanEvents(out, w.Events)
	}
	return nil
}

func (c *WatchRunCmd) renderHumanEvents(out io.Writer, events []domain.WatchEvent) {
	for _, e := range events {
		if c.Notify {
			fmt.Fprintln(out, notifyLine(e))
			continue
		}
		dealSuffix := ""
		if e.IsDeal && e.Deal != nil {
			dealSuffix = fmt.Sprintf("  [DEAL -%.0f%% vs median %.0f %s]", e.Deal.DiscountPct, e.Deal.BenchmarkPrice, e.Deal.Unit)
		}
		switch e.Type {
		case domain.WatchEventNew:
			fmt.Fprintf(out, "NEW       %d  %s  %s%s\n", e.ID, domain.FormatMoney(e.Price, domain.CurrencyKM), e.Title, dealSuffix)
		case domain.WatchEventPriceChanged:
			fmt.Fprintf(out, "PRICE     %d  %s → %s  %s%s\n", e.ID,
				domain.FormatMoney(e.OldPrice, domain.CurrencyKM), domain.FormatMoney(e.Price, domain.CurrencyKM), e.Title, dealSuffix)
		case domain.WatchEventRemoved:
			fmt.Fprintf(out, "REMOVED   %d  %s\n", e.ID, e.Title)
		}
	}
}

func notifyLine(e domain.WatchEvent) string {
	switch e.Type {
	case domain.WatchEventNew:
		return fmt.Sprintf("NEW %d %.0f %s", e.ID, e.Price, e.URL)
	case domain.WatchEventPriceChanged:
		return fmt.Sprintf("PRICE %d %.0f %.0f %s", e.ID, e.OldPrice, e.Price, e.URL)
	default:
		return fmt.Sprintf("REMOVED %d %s", e.ID, e.URL)
	}
}

type WatchListCmd struct {
	OutputFlags `embed:""`
}

func (c *WatchListCmd) Run(_ context.Context, _ port.PikGateway, out io.Writer) error {
	store, err := service.DefaultWatchStore()
	if err != nil {
		return err
	}
	infos, err := store.List()
	if err != nil {
		return err
	}
	t, err := openOutput(c.OutputFlags, out)
	if err != nil {
		return err
	}
	defer t.close()
	if err := rejectTabular(t, "pik watch list"); err != nil {
		return err
	}
	if len(t.fields) == 0 && !t.human {
		if t.format == "jsonl" {
			return writeJSONLines(t.w, infos)
		}
		return writeJSONDoc(t.w, map[string]any{"schema_version": domain.SchemaVersion, "watches": infos}, true)
	}
	for _, info := range infos {
		extra := ""
		if info.MinDiscount > 0 {
			extra += fmt.Sprintf("  deal>=%.0f%%", info.MinDiscount)
		}
		if info.UnseenCount > 0 {
			extra += fmt.Sprintf("  %d unseen", info.UnseenCount)
		}
		fmt.Fprintf(t.w, "%-24s %d listings  last run %s%s\n    %s\n", info.Name, info.Listings, orNever(info.LastRun), extra, info.Search)
	}
	return nil
}

type WatchRmCmd struct {
	OutputFlags `embed:""`
	Name        string `arg:"" help:"Watch name."`
}

func (c *WatchRmCmd) Run(_ context.Context, _ port.PikGateway, out io.Writer) error {
	store, err := service.DefaultWatchStore()
	if err != nil {
		return err
	}
	if err := store.Remove(c.Name); err != nil {
		return err
	}
	if inferFormat(c.OutputFlags) != "txt" {
		t, err := openOutput(c.OutputFlags, out)
		if err != nil {
			return err
		}
		defer t.close()
		if err := rejectTabular(t, "pik watch rm"); err != nil {
			return err
		}
		return writeJSONDoc(t.w, map[string]any{
			"schema_version": domain.SchemaVersion,
			"removed":        c.Name,
		}, t.format == "json")
	}
	fmt.Fprintf(out, "removed watch %s\n", c.Name)
	return nil
}

func parseSearchFlags(s string) (*SearchCmd, error) {
	args, err := service.SplitShellArgs(s)
	if err != nil {
		return nil, err
	}
	var cmd SearchCmd
	parser, err := kong.New(&cmd, kong.Name("pik search"))
	if err != nil {
		return nil, err
	}
	if _, err := parser.Parse(args); err != nil {
		return nil, err
	}
	return &cmd, nil
}

func orNever(s string) string {
	if s == "" {
		return "never"
	}
	return s
}

// WatchHistoryCmd displays persisted listing price trajectories or watch market trends.
type WatchHistoryCmd struct {
	OutputFlags `embed:""`
	Target      string `arg:"" help:"Watch name, listing ID, or PIK listing URL."`
	Since       string `name:"since" help:"Only include records from the last duration (e.g. 7d, 30d, 24h)."`

	// nowFn allows tests to inject a deterministic clock.
	nowFn func() time.Time
}

func (c *WatchHistoryCmd) Run(_ context.Context, _ port.PikGateway, out io.Writer) error {
	targetStr := strings.TrimSpace(c.Target)
	if targetStr == "" {
		return fmt.Errorf("watch name, listing ID, or URL is required")
	}

	nowFn := c.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	var since *time.Time
	if s := strings.TrimSpace(c.Since); s != "" {
		dur, err := domain.ParseAgeDuration(s)
		if err != nil || dur <= 0 {
			return fmt.Errorf("invalid --since %q: expected a positive duration like 7d, 30d, or 24h", c.Since)
		}
		t := nowFn().UTC().Add(-dur)
		since = &t
	}

	histStore, err := service.DefaultWatchHistoryStore()
	if err != nil {
		return err
	}

	t, err := openOutput(c.OutputFlags, out)
	if err != nil {
		return err
	}
	defer t.close()

	if listingID, parseErr := domain.ParseListingID(targetStr); parseErr == nil {
		hist, err := histStore.QueryListing(listingID, since)
		if err != nil {
			return err
		}
		// If no listing history exists and a watch literally has this name, fall back to watch market history.
		if len(hist.Points) == 0 {
			if ws, wsErr := service.DefaultWatchStore(); wsErr == nil {
				if _, getErr := ws.Get(targetStr); getErr == nil {
					rep, err := histStore.QueryMarket(targetStr, since)
					if err != nil {
						return err
					}
					return renderMarketHistory(t, rep, c.Since)
				}
			}
		}
		return renderListingHistory(t, hist)
	}

	rep, err := histStore.QueryMarket(targetStr, since)
	if err != nil {
		return err
	}
	return renderMarketHistory(t, rep, c.Since)
}

func renderListingHistory(t outputTarget, h domain.ListingPriceHistory) error {
	switch t.format {
	case "json":
		return writeJSONDoc(t.w, h, true)
	case "jsonl":
		return writeJSONLines(t.w, h.Points)
	case "csv", "tsv":
		w := csv.NewWriter(t.w)
		if t.format == "tsv" {
			w.Comma = '\t'
		}
		if err := w.Write([]string{"ts", "watch", "listing_id", "event", "price", "prev_price", "delta_km", "delta_pct", "title", "category_id"}); err != nil {
			return err
		}
		for _, p := range h.Points {
			deltaKM := ""
			deltaPct := ""
			if p.PrevPrice > 0 && p.Price > 0 && p.Event == domain.HistoryEventPriceChanged {
				dk := p.Price - p.PrevPrice
				dp := (dk / p.PrevPrice) * 100
				deltaKM = formatFloatTrim(dk)
				deltaPct = fmt.Sprintf("%.1f", dp)
			}
			prevStr := ""
			if p.PrevPrice > 0 {
				prevStr = formatFloatTrim(p.PrevPrice)
			}
			catStr := ""
			if p.CategoryID > 0 {
				catStr = strconv.Itoa(p.CategoryID)
			}
			if err := w.Write([]string{
				p.Timestamp,
				p.Watch,
				strconv.Itoa(p.ListingID),
				p.Event,
				formatFloatTrim(p.Price),
				prevStr,
				deltaKM,
				deltaPct,
				p.Title,
				catStr,
			}); err != nil {
				return err
			}
		}
		w.Flush()
		return w.Error()
	}

	if len(h.Points) == 0 {
		fmt.Fprintf(t.w, "no price history recorded for listing #%d\n", h.ListingID)
		return nil
	}

	header := fmt.Sprintf("Listing #%d", h.ListingID)
	if h.Title != "" {
		header += " — " + h.Title
	}
	fmt.Fprintln(t.w, header)

	summary := fmt.Sprintf("First seen: %s (%s)", historyDate(h.FirstSeen), domain.FormatMoney(h.InitialPrice, domain.CurrencyKM))
	if h.CurrentPrice > 0 {
		summary += fmt.Sprintf("  Current: %s", domain.FormatMoney(h.CurrentPrice, domain.CurrencyKM))
		if h.InitialPrice > 0 && h.TotalDeltaKM != 0 {
			summary += fmt.Sprintf(" (%s / %+.1f%%)", formatSignedKM(h.TotalDeltaKM), h.TotalDeltaPct)
		}
	}
	if h.LowestPrice > 0 && h.HighestPrice > 0 {
		summary += fmt.Sprintf("  Range: %s–%s", formatNumberNoUnit(h.LowestPrice), domain.FormatMoney(h.HighestPrice, domain.CurrencyKM))
	}
	fmt.Fprintln(t.w, summary)
	fmt.Fprintln(t.w)

	tw := tabwriter.NewWriter(t.w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DATE\tEVENT\tPRICE\tDELTA")
	for _, p := range h.Points {
		priceStr := "—"
		if p.Price > 0 {
			priceStr = domain.FormatMoney(p.Price, domain.CurrencyKM)
		}
		deltaStr := "—"
		if p.PrevPrice > 0 && p.Price > 0 && p.Price != p.PrevPrice {
			dk := p.Price - p.PrevPrice
			dp := (dk / p.PrevPrice) * 100
			deltaStr = fmt.Sprintf("%s (%+.1f%%)", formatSignedKM(dk), dp)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", historyDate(p.Timestamp), p.Event, priceStr, deltaStr)
	}
	return tw.Flush()
}

func renderMarketHistory(t outputTarget, rep domain.MarketHistoryReport, sinceLabel string) error {
	switch t.format {
	case "json":
		return writeJSONDoc(t.w, rep, true)
	case "jsonl":
		return writeJSONLines(t.w, rep.Points)
	case "csv", "tsv":
		w := csv.NewWriter(t.w)
		if t.format == "tsv" {
			w.Comma = '\t'
		}
		if err := w.Write([]string{"ts", "watch", "count", "min", "p25", "median", "mean", "p75", "max"}); err != nil {
			return err
		}
		for _, p := range rep.Points {
			if err := w.Write([]string{
				p.Timestamp,
				p.Watch,
				strconv.Itoa(p.Count),
				formatFloatTrim(p.Min),
				formatFloatTrim(p.P25),
				formatFloatTrim(p.Median),
				formatFloatTrim(p.Mean),
				formatFloatTrim(p.P75),
				formatFloatTrim(p.Max),
			}); err != nil {
				return err
			}
		}
		w.Flush()
		return w.Error()
	}

	if len(rep.Points) == 0 {
		fmt.Fprintf(t.w, "no market history recorded for watch %q\n", rep.Watch)
		return nil
	}

	fmt.Fprintf(t.w, "Watch: %s\n", rep.Watch)
	deltaLabel := "Delta"
	if s := strings.TrimSpace(sinceLabel); s != "" {
		deltaLabel = s + " Delta"
	}
	deltaPart := "—"
	if rep.InitialMedian > 0 {
		deltaPart = fmt.Sprintf("%s (%+.1f%%)", formatSignedKM(rep.MedianDeltaKM), rep.MedianDeltaPct)
	}
	fmt.Fprintf(t.w, "Runs: %d  Latest Median: %s  %s: %s  Sparkline: %s\n\n",
		rep.Runs,
		domain.FormatMoney(rep.LatestMedian, domain.CurrencyKM),
		deltaLabel,
		deltaPart,
		rep.Sparkline,
	)

	tw := tabwriter.NewWriter(t.w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DATE\tCOUNT\tMIN\tMEDIAN\tMAX")
	for _, p := range rep.Points {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n",
			historyDate(p.Timestamp),
			p.Count,
			domain.FormatMoney(p.Min, domain.CurrencyKM),
			domain.FormatMoney(p.Median, domain.CurrencyKM),
			domain.FormatMoney(p.Max, domain.CurrencyKM),
		)
	}
	return tw.Flush()
}

// WatchPruneCmd compacts watch history logs by deleting records older than a cutoff.
type WatchPruneCmd struct {
	OutputFlags `embed:""`
	OlderThan   string `name:"older-than" default:"180d" help:"Delete history records older than this duration (e.g. 90d, 180d, 720h)."`

	// nowFn allows tests to inject a deterministic clock.
	nowFn func() time.Time
}

func (c *WatchPruneCmd) Run(_ context.Context, _ port.PikGateway, out io.Writer) error {
	dur, err := domain.ParseAgeDuration(strings.TrimSpace(c.OlderThan))
	if err != nil || dur <= 0 {
		return fmt.Errorf("invalid --older-than %q: expected a positive duration like 90d, 180d, or 720h", c.OlderThan)
	}
	histStore, err := service.DefaultWatchHistoryStore()
	if err != nil {
		return err
	}
	nowFn := c.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	res, err := histStore.Prune(dur, nowFn())
	if err != nil {
		return err
	}

	if inferFormat(c.OutputFlags) != "txt" {
		t, err := openOutput(c.OutputFlags, out)
		if err != nil {
			return err
		}
		defer t.close()
		if err := rejectTabular(t, "pik watch prune"); err != nil {
			return err
		}
		return writeJSONDoc(t.w, res, t.format == "json")
	}

	fmt.Fprintf(out, "pruned watch history older than %s (cutoff %s): removed %d listing points (kept %d), removed %d market points (kept %d)\n",
		c.OlderThan, historyDate(res.Cutoff), res.ListingsRemoved, res.ListingsKept, res.MarketsRemoved, res.MarketsKept)
	return nil
}

func historyDate(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func formatSignedKM(v float64) string {
	sign := "+"
	abs := v
	if v < 0 {
		sign = "-"
		abs = -v
	}
	return sign + domain.FormatMoney(abs, domain.CurrencyKM)
}

func formatNumberNoUnit(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.005 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return fmt.Sprintf("%.2f", v)
}

func formatFloatTrim(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.0001 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}
