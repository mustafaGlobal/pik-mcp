# pik-mcp

Search, track, compare, and manage [PIK](https://pik.ba) listings from a plain scripting **CLI** or an **MCP server** for AI agents.

## Features

- **Plain scripting CLI (`pik <command>`):** Unauthenticated search, discovery, public reviews (`dojmovi`), PIK Shops directory search, seller phone reveal (`Prikaži broj`), public listing Q&A (`pitanja`), side-by-side comparison, deal hunting, derived car/real-estate/tech filters, saved watches with price history & background service, direct messaging, native favorites & followed sellers, account notifications, OLX Delivery (`Brza dostava`) orders, BH Post Express shipment tracking, price offers (`Ponude`), auctions (`Aukcije`: browse, bid history, your bids, binding bids), promotion history (`Promocije`), per-listing analytics, credit history, and full seller management (CRUD, bulk ops, CSV/JSON catalog sync, quota-aware auto-refresh).
- **MCP Server (`pik mcp`):** 54 read/discovery/watch/auction/account tools enabled by default + 40 write/mutation tools behind explicit opt-in (`--enable-writes`), over `stdio` or streamable HTTP with OAuth 2.0 PKCE, Cloudflare tunnels, and JSONL audit logging.
- **Machine-first output:** Every command supports `--json` (schema v1, stable field names, unformatted numbers), `--jsonl`, CSV/TSV export (`--out`), and `--fields` projection. Diagnostics go to `stderr` so `stdout` stays clean.

---

## Installation

### Quick install (`curl`, Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/mustafaGlobal/pik-mcp/main/install.sh | sh
```

Downloads the latest GitHub Release for your OS/arch, verifies SHA-256 against `checksums.txt`, and installs `pik` to `~/.local/bin` (override with `INSTALL_DIR=/usr/local/bin` or pin with `VERSION=v0.1.0`).

### Go (`go install`)

```bash
go install github.com/mustafaGlobal/pik-mcp/cmd/pik@latest
```

### Updates & shell completions

```bash
pik version            # Print version, commit, and build date (--json supported)
pik update --check     # Check for newer releases without modifying the binary
pik update             # Download, verify SHA-256 against checksums.txt, and atomically swap

source <(pik completion bash)
source <(pik completion zsh)
pik completion fish | source
pik completion powershell | Out-String | Invoke-Expression   # PowerShell (add to $PROFILE)
```

---

## Add to Claude & Codex (MCP)

### Let your agent install & configure it

Paste this prompt into **Claude Code** or **Codex**:

```text
Install the pik CLI from https://github.com/mustafaGlobal/pik-mcp using `curl -fsSL https://raw.githubusercontent.com/mustafaGlobal/pik-mcp/main/install.sh | sh` (or `go install github.com/mustafaGlobal/pik-mcp/cmd/pik@latest` if needed), ensure ~/.local/bin is on PATH, and verify with `pik version`. Then register `pik mcp` as a read-only MCP server for this client (`claude mcp add -s user pik -- pik mcp` for Claude Code, `codex mcp add pik -- pik mcp` for Codex, or the client's MCP config). Do not enable `--enable-writes` unless I ask.
```

### Manual setup

After installing `pik`, register it as a local `stdio` MCP server in one command. Public search, comparison, deal hunting, discovery, and watch tools work immediately without logging in; run `pik login` once if you also want account reads or seller writes.

### Claude Code

```bash
# Read-only (default — 54 search, analytics, discovery, watch, auction & account read tools)
claude mcp add -s user pik -- pik mcp

# Optional: also enable 40 write/mutation tools (listings CRUD/bulk/sync, messaging, Q&A, favorites, follows, notifications, orders, price offers, auction bids)
claude mcp add -s user pik -- pik mcp --enable-writes
```

Verify with `claude mcp list`.

### Codex (OpenAI Codex CLI)

```bash
# Read-only (default)
codex mcp add pik -- pik mcp

# Optional: enable seller write tools
codex mcp add pik -- pik mcp --enable-writes
```

Or add it directly to `~/.codex/config.toml`:

```toml
[mcp_servers.pik]
command = "pik"
args = ["mcp"] # add "--enable-writes" to enable seller write tools
```

### Claude Desktop

Add `pik` to your `claude_desktop_config.json` (`~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, `%APPDATA%\Claude\claude_desktop_config.json` on Windows, `~/.config/Claude/claude_desktop_config.json` on Linux) and restart Claude Desktop:

```json
{
  "mcpServers": {
    "pik": {
      "command": "pik",
      "args": ["mcp"]
    }
  }
}
```

> **Tip:** If Claude Desktop can't find `pik` on its default `PATH`, use the full path from `which pik` (e.g. `~/.local/bin/pik`). For remote HTTP + OAuth 2.0 PKCE (Claude web, ChatGPT desktop, multi-user), see [MCP Server](#mcp-server) below and [docs/mcp-server.md](docs/mcp-server.md).

---

## CLI

`pik <keyword>` is shorthand for `pik search <keyword>`. See [docs/cli-reference.md](docs/cli-reference.md) for the full command and flag reference.

### Search, comparison, discovery, and analytics (no login required)

```bash
# Cars: canton, budget, fuel, and validated category attributes
pik search -c 18 --canton 3 --price-to 9780 --fuel benzin
pik attributes 18
pik search -c 18 --attr gorivo:benzin --attr godiste:2008-2013

# Tech & electronics: derived RAM, SSD, CPU, and generation filters
pik search "ThinkPad" -c 39 --min-ram 16 --min-ssd 512 --min-cpu-gen 10 --fields id,title,price,ram_gb,ssd_gb

# Real estate: unit pricing (KM/m²), strict city check, cross-seller dedupe, deal hunting
pik search -c 23 --city Tuzla --has-price --strict-city --exclude-noise --dedupe-cross-seller --sort-by price_per_m2
pik deals -c 23 --city Tuzla --strict-city --attr kvadrata>=55 --per-unit m2 --min-discount 20

# Side-by-side comparison (2–10 listings), detail hydration, similar ads, seller storefront, reviews & public Q&A
pik compare 80511083 80511901 --only-diff --near Tuzla
pik show 80511083
pik similar https://olx.ba/artikal/79571154 --limit 20
pik seller <username> --all-pages
pik reviews <username> --rating positive
pik shops search alati --city Bijeljina           # PIK Shops directory by name (+ city)
pik show 80511083 --phone                          # seller's phone number (login; like 'Prikaži broj')
pik questions list 79571154
pik auctions list --has-bids --reserve-met         # auctions (Aukcije); pik auctions show <id> for the current bid and history

# Category & location discovery
pik categories --suggest "audi"
pik categories --find "automobili"
pik cities --id 120
pik locations --countries
```

### Saved searches, price history & background service

```bash
# Save searches and track new, price-changed, and removed listings
pik watch add tuzla-cars --search "-c 18 --canton 3 --price-to 9780 --fuel benzin" --min-discount 15
pik watch run tuzla-cars --json
pik watch run --all --interval 15m --webhook https://ntfy.sh/my-pik-alerts --desktop
pik watch history 80511083
pik watch history tuzla-cars --since 30d
pik watch prune --older-than 90d

# Install as a user-level background daemon (systemd on Linux, launchd on macOS, Task Scheduler on Windows)
pik watch service install --interval 15m --webhook https://ntfy.sh/my-pik-alerts
pik watch service status
pik watch service logs --follow
pik watch service remove
```

### Authentication & seller management (optional)

Public search, analytics, and taxonomy commands work unauthenticated. Seller commands authenticate lazily via `PIK_TOKEN`, `~/.config/pik/auth.json` (`0600`, written by `pik login`; named profiles via `--profile <name>` / `PIK_PROFILE`), or `PIK_USERNAME` + `PIK_PASSWORD`.

```bash
# Sign-in, profiles, profile info, inventory, and quotas
pik login
pik login --profile shop
pik login --token                     # Google/Facebook accounts: paste a PIK token (hidden prompt or stdin)
pik auth status
pik auth profiles
pik me
pik my-listings --state active        # active | finished | inactive | expired | hidden
pik limits

# Listing CRUD, pricing assistant & lifecycle
pik listings create --interactive
pik listings create --title "ThinkPad T14" -c 39 --price 1250 --state used --city-id 120
pik listings price-suggest 80511083
pik listings update 80511083 --price 1190
pik listings publish 80511083
pik listings refresh 80511083
pik listings hide 80511083
pik listings finish 80511083
pik listings delete 80511083 --yes

# Bulk operations, catalog sync & quota-aware auto-refresh
pik listings refresh --all --dry-run
pik listings sync --file catalog.csv --dry-run
pik listings auto-refresh --once --min-age 24h --reserve-free 1 --dry-run

# Images, discounts, and paid sponsorships
pik listings image upload 80511083 ./photo1.jpg https://example.com/photo2.png
pik listings image main 80511083 <image-id>
pik listings image delete 80511083 <image-id> --yes
pik listings discount set 80511083 --price 1090 --days 7
pik listings sponsor price 80511083 --type 1 --days 7 --refresh-every 6
pik listings sponsor buy 80511083 --type 1 --days 7 --yes

# Direct messaging, public Q&A, favorites, followed sellers, notifications, OLX Delivery orders & analytics
pik messages list                                        # --filter inbox|saved|unread|questions | -q <query> | --json
pik messages save <conversation-id>                      # or: pik messages unsave <conversation-id>
pik messages read <conversation-id> --mark-seen
pik messages send --to <username> --listing 79571154 -m "Pozdrav, je li dostupno?"
pik questions ask 79571154 "Može li zamjena?"
pik questions reply 79571154 <question-id> "Samo keš."
pik favorites list                                       # add/rm: pik favorites add|rm <id|url>
pik following list                                       # add/rm: pik following add|rm <username>
pik notifications list                                   # delete <id> --yes | clear-read --yes | --json
pik orders list --role buying                            # all | buying | selling
pik orders list --state active --courier bhp -q lenovo   # --payment card|cod
pik orders show <order-id>
pik orders track <order-id>                              # stage, courier, tracking number, milestones
pik track <order-id|EE123456785BA>                      # shipment status; posta.ba scans need PIK_BHPOSTA_TRACKING=1
pik orders accept <order-id> --yes                       # or: pik orders cancel <order-id> --yes
pik offers list <conversation-id>                       # price offers (Ponude) in a conversation
pik offers send <conversation-id> --price 120 --yes     # binding; also: pik offers accept|decline <conversation-id> --yes
pik auctions my-bids                                    # auctions you bid on (Aukcije)
pik auctions bid <listing-id> --amount 125 --yes        # binding bid; the first bid reserves the participation fee in PIK credits
pik listings stats 79571154                              # --json | --csv
pik credits history                                      # --json | --jsonl | --csv
```

> **HTTP & caching:** Requests are paced (2 req/s, concurrency 2, hard cap 4), retry HTTP 429 with backoff/`Retry-After`, and cache responses for 15 minutes. Tune with `--no-cache`, `--offline`, `--cache DIR`, `--cache-ttl`, `--rps`, `--concurrency`, `--timeout`, `-v`, or `PIK_BASE_URL`.

---

## MCP Server

Expose PIK to Claude Code, Claude Desktop, Codex, Cursor, ChatGPT, and other MCP clients. See [Add to Claude & Codex (MCP)](#add-to-claude--codex-mcp) above for quick local setup and [docs/mcp-server.md](docs/mcp-server.md) for OAuth setup, remote tunnels, and the complete tool catalog.

```bash
# Local stdio transport (default — 54 read/discovery/watch/auction/account tools)
pik mcp

# Enable 40 write/mutation tools (opt-in)
pik mcp --enable-writes

# Remote streamable HTTP with Cloudflare tunnel + OAuth 2.0 PKCE
pik mcp --http :8080 --tunnel --oauth

# ...and run every user's saved watches every 15 minutes (opt-in, minimum 5m)
pik mcp --http :8080 --tunnel --oauth --watch-interval 15m
```

- **Default tools (54):** Search & analytics (`search_listings`, `get_listing`, `get_listings_batch`, `compare_listings`, `find_deals`, `find_similar`, `suggest_listing_price`), discovery & taxonomy (16 tools including `get_user_profile`, `list_user_reviews`, `list_listing_questions`, `search_shops`, and `validate_listing_draft`), saved watches & price history (`watch_list`, `watch_add`, `watch_update`, `watch_run`, `watch_remove`, `watch_history`, `watch_prune`), auctions (`list_auctions`, `get_auction`, and the authenticated `list_my_bids`), and authenticated account reads (20 tools: `get_me`, `list_my_listings`, `get_listing_limits`, `get_refresh_limits`, `get_sponsor_price`, `get_account_overview`, `list_conversations`, `read_conversation`, `list_favorites`, `list_followed_sellers`, `list_notifications`, `list_orders`, `get_order`, `track_order`, `track_shipment`, `list_offers`, `list_promotions`, `get_listing_stats`, `list_credit_transactions`, `reveal_listing_phone`).
- **Write tools (40, opt-in via `--enable-writes` or `PIK_MCP_ENABLE_WRITES=1`):** Listing CRUD, cloning (`clone_listing`), one-step relisting (`relist_listing`), lifecycle, bulk lifecycle (`bulk_lifecycle_listings`), bulk discounts (`set_discounts_bulk`), bulk refresh, quota-aware auto-refresh (`auto_refresh_listings`), SKU catalog sync (`sync_listings_catalog`), price updates, images, discounts, sponsorships, direct messaging (`send_message`, `mark_conversation_seen`, `save_conversation`, `unsave_conversation`), public Q&A (`ask_listing_question`, `reply_listing_question`), favorites & follows (`save_favorite`, `remove_favorite`, `follow_seller`, `unfollow_seller`), account notifications (`delete_notification`, `clear_read_notifications`), OLX Delivery orders (`accept_order`, `cancel_order`), price offers (`send_offer`, `accept_offer`, `decline_offer`), and auction bids (`place_bid`). Paid/destructive actions, notification deletes, state-changing order actions, binding offer actions, and auction bids require `confirm=true`, are gated by OAuth `read write` scope, and are logged to `~/.config/pik/audit.jsonl` (`0600`).

---

## Documentation

- [CLI Reference](docs/cli-reference.md) — Detailed command usage, derived filters, bulk operations, catalog sync format, auto-refresh scheduler, and watch background service.
- [MCP Server Guide](docs/mcp-server.md) — Claude Desktop / Cursor configuration, remote OAuth 2.0 PKCE + tunnel setup, static token mode, elicitation, audit logging, and full tool list.

## License

[MIT](LICENSE)
