# MCP Server Guide

`pik mcp` exposes PIK search, analytics, saved watches, and (optionally) seller management over the [Model Context Protocol (MCP)](https://modelcontextprotocol.io/).

---

## Transports

### 1. Local `stdio` (Claude Code, Codex, Claude Desktop, Cursor, Windsurf)

```bash
pik mcp
```

#### Agent Self-Install Prompt

Paste this prompt into **Claude Code** or **Codex** to install `pik` and register the MCP server automatically:

```text
Install the pik CLI from https://github.com/mustafaGlobal/pik-mcp using `curl -fsSL https://raw.githubusercontent.com/mustafaGlobal/pik-mcp/main/install.sh | sh` (or `go install github.com/mustafaGlobal/pik-mcp/cmd/pik@latest` if needed), ensure ~/.local/bin is on PATH, and verify with `pik version`. Then register `pik mcp` as a read-only MCP server for this client (`claude mcp add -s user pik -- pik mcp` for Claude Code, `codex mcp add pik -- pik mcp` for Codex, or the client's MCP config). Do not enable `--enable-writes` unless I ask.
```

#### Claude Code

```bash
# Read-only (default)
claude mcp add -s user pik -- pik mcp

# With seller write/mutation tools enabled
claude mcp add -s user pik -- pik mcp --enable-writes
```

#### Codex (OpenAI Codex CLI)

```bash
# Read-only (default)
codex mcp add pik -- pik mcp

# With seller write/mutation tools enabled
codex mcp add pik -- pik mcp --enable-writes
```

Or in `~/.codex/config.toml`:

```toml
[mcp_servers.pik]
command = "pik"
args = ["mcp"]
```

To enable seller writes in `config.toml`, set `args = ["mcp", "--enable-writes"]`.

#### Claude Desktop / Cursor / Windsurf

Add to `claude_desktop_config.json` (`~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, `%APPDATA%\Claude\claude_desktop_config.json` on Windows, `~/.config/Claude/claude_desktop_config.json` on Linux) or your editor's MCP JSON config:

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

> **Tip:** GUI apps like Claude Desktop often don't inherit `~/.local/bin` in `PATH`. If it fails to launch `pik`, replace `"command": "pik"` with the absolute path from `which pik`.

To allow seller write/mutation tools (disabled by default):

```json
{
  "mcpServers": {
    "pik": {
      "command": "pik",
      "args": ["mcp", "--enable-writes"]
    }
  }
}
```

You can also enable writes via `PIK_MCP_ENABLE_WRITES=1` and select a named auth profile via `--profile <name>` or `PIK_PROFILE=<name>`.

### 2. Streamable HTTP + OAuth 2.0 PKCE (Recommended for Remote Clients)

For remote web clients (ChatGPT desktop, Claude web/desktop remote MCP, etc.):

```bash
pik mcp --http :8080 --tunnel --oauth
```

- `--tunnel` starts an ephemeral `*.trycloudflare.com` tunnel (for a stable URL, use a named Cloudflare tunnel on your own domain).
- `--oauth` enables OAuth 2.0 Authorization Code + PKCE with Dynamic Client Registration (discovery at `<server-url>/.well-known/oauth-authorization-server`).
- **Open multi-user & strict PIK login-only:** Every user signs in directly with their own PIK username/email and password — or a PIK bearer token (useful for Google/Facebook-registered accounts; the **PIK Token** tab explains where to copy it, rejects malformed values before contacting PIK, and says plainly when a token has expired or was revoked) — on the OAuth consent page and individually chooses `read` (default, read-only) or `read write` (enables seller write tools on their own account). Pass `--token <invite>` only if you also want an invite code on the consent page. The PIK password is exchanged directly with PIK for a session token and is never stored. Requests without a valid PIK session (including stale single-user grants or expired PIK tokens) are rejected with `401` with no anonymous search fallback. Each user's PIK token and saved watches/history are isolated under `~/.config/pik/users/<user-id>/` while the public search cache remains shared.
- Registered clients and OAuth tokens persist under `~/.config/pik/`.
- **Server-side watch scheduler (opt-in):** `pik mcp --http :8080 --oauth --watch-interval 15m` (or `PIK_MCP_WATCH_INTERVAL=15m`) runs every user's saved watches on that interval, so their alerts arrive without anyone calling `watch_run`. The minimum is `5m`; the first pass starts one minute after launch, and a pass that is still running makes the next one skip instead of overlapping. Users run one after another through the server's shared rate limiter and search cache, each against their own `users/<user-id>/watches.json` and history with their own `min_discount` thresholds; one user's error, timeout (one interval at most) or corrupt file is logged and the rest still run. New and price-drop events go to that watch's webhooks and to that user's `pik://watches` subscriptions. Webhooks must be HTTPS and are refused if they point at loopback, private, link-local, CGNAT or other reserved addresses, including after DNS resolution and redirects; `--watch-allow-private-webhooks` lifts that (and allows plain `http`) for trusted self-hosted receivers only. The scheduler never runs `--exec` commands or desktop notifications. Each pass logs one line per user to `stderr` with counts only, never webhook URLs.

### 3. Streamable HTTP + Static Token

```bash
pik mcp --http :8080 --tunnel --token my-secret
```

Clients pass either `Authorization: Bearer my-secret` or `X-MCP-Token: my-secret`.

> **Loopback safety:** When `--http` listens on a non-loopback address (e.g. `:8080` or `0.0.0.0:8080`) without `--token`, a random token is automatically generated and enforced. Bind explicitly to `127.0.0.1:8080` for unauthenticated local-only access.

---

## Tool Catalog

### Enabled by Default (54 Tools)

| Category | Tools |
| :--- | :--- |
| **Search & Analytics (7)** | `search_listings`, `get_listing`, `get_listings_batch`, `compare_listings`, `find_deals`, `find_similar`, `suggest_listing_price` |
| **Discovery & Taxonomy (14)** | `list_categories`, `suggest_category`, `find_category`, `get_category`, `list_attributes`, `list_locations`, `list_countries`, `list_cities`, `get_city`, `list_brands`, `list_models`, `list_user_listings`, `get_user_profile`, `validate_listing_draft` |
| **PIK Shops & Seller Phone (2)** | `search_shops` (public; `query` name text, optional `city` name or ID, `page`; no canton/category filter exists), `reveal_listing_phone` (authenticated; `listing_id` or `id_or_url`; returns `status` available/hidden/unavailable and OLX.ba may record the reveal) |
| **Saved Watches & History (7)** | `watch_list`, `watch_add`, `watch_update`, `watch_run`, `watch_remove`, `watch_history`, `watch_prune` |
| **Account Reads (6, authenticated)** | `get_me`, `get_account_overview`, `list_my_listings`, `get_listing_limits`, `get_refresh_limits`, `get_sponsor_price` |
| **Price Offers (1, authenticated)** | `list_offers` (offers of one conversation; `status` is normalized, the OLX label stays in `raw_status`) |
| **Auctions (3; `list_my_bids` authenticated)** | `list_auctions` (public; the olx.ba/aukcije filters `category_id`, `has_bids`, `reserve_met`, `buy_now`, `upcoming`, `newest`), `get_auction` (public, never cached; current bid, `min_next_bid`, start/buy-now prices, `reserve_met`, counts, `ends_at`, participation fee, bid history; `listing_id` or `id_or_url`), `list_my_bids` (authenticated). API routes are not verified yet; check `warnings` |
| **Promotion History (1, authenticated)** | `list_promotions` (`state` active/scheduled/finished; read-only, spends no credits) |
| **Shipment Tracking (1, authenticated)** | `track_shipment` (`order_id` or BH Post Express `tracking_number`; `source` is `posta.ba` or `olx_order`; posta.ba scans need `PIK_BHPOSTA_TRACKING=1` on the server and posta.ba currently shows a reCAPTCHA check) |

`search_listings` returns the same schema-v1 `SearchDocument` as `pik search --json`, supporting multi-target filters (`category_ids`, `brand_ids`, `model_ids`, `canton_ids`, `city_ids`), OR-merged keywords (`or_keywords` or `'a | b'` / `'a OR b'`), `available_only` (default `true`), `has_price`, `location` (city/canton name resolution), geospatial filtering & distance ranking (`near` city or `lat,lon`, `radius_km`, `sort_by: "distance"` populating `distance_km`), `seller_type` (`all`/`shop`/`private`), `strict_city`, `only_discounted`/`min_discount`, `delivery`, `min_photos`, `has_description`, `require` (equipment attributes), `title_contains`, `exclude_noise`, `exclude_brand`, `exclude_model`, `desc_contains`/`desc_excludes`, `dedupe_cross_seller`, `currency` (`KM`/`EUR`) & `budget_eur` (`1 EUR = 1.95583 KM`), aggregations (`facets`, `price_stats`, `count_only`, `fast_count`), validated `attributes` (`gorivo:benzin;godiste:2008-2013`), vehicle shorthand filters (`min_year`/`max_year`, `min_km`/`max_km`, `min_power`/`max_power`, `min_hp`/`max_hp`, `fuel`, `transmission`), derived tech filters, freshness filters (`created_since`, `refreshed_since`, `updated_since`, `max_age_days`, `max_refresh_age_days`), `include_snippets` (attaches compact plain-text `description_snippet` without embedding full `detail` objects), `verify_details` (hydrate live details before ranking), `fresh` (bypass stale HTTP cache, default `true`), bounded `all_pages`, `meta.has_more`, `dedupe`, `fields` projection, compact/full shaping, and `relevance`/`price_asc`/`price_desc`/`date_desc`/year/km/`distance`/`discount`/`price_per_m2` sorting. `get_listing` accepts either numeric `id` or `id_or_url` (including slugged URLs like `https://olx.ba/artikal/laptop-lenovo-...-79571154`) plus `include_images`, and is the authoritative source of truth for price, active status, `created_at`, `price_changes`, and provenance-tagged `field_facts`. `get_listings_batch` fetches up to 10 listing IDs or URLs in parallel with bounded concurrency and partial error reporting (`errors[]`). `find_deals` also accepts `exclude_brand`, `exclude_model`, and freshness filters alongside its benchmark and unit-pricing filters.

### Built-in Prompts (4 Prompts)

Reusable MCP prompts (`prompts/list`, `prompts/get`) let clients like Claude Desktop, Claude Code, Codex, and Cursor launch guided multi-step workflows in one click:

| Prompt | Arguments | Workflow |
| :--- | :--- | :--- |
| `hunt_deals` | `category` *(required)*, `location`, `budget_km`, `notes` | Resolves category/location IDs, benchmarks deals with `find_deals`, verifies top candidates via `get_listings_batch`, and compares finalists with `compare_listings`. |
| `audit_my_listings` | `state` *(default `active`: `active`/`finished`/`inactive`/`expired`/`hidden`)* | Runs `get_account_overview`, `list_my_listings`, and `suggest_listing_price` to flag stale or overpriced ads. |
| `draft_new_listing` | `item_description` *(required)*, `location` | Runs `suggest_category`, `get_category`, `list_attributes`, `suggest_listing_price`, and `validate_listing_draft` before any write. |
| `setup_price_watch` | `query_description` *(required)*, `min_discount` | Resolves taxonomy/location IDs, validates filters with `search_listings`, creates the watch via `watch_add`, and runs an initial baseline pass with `watch_run`. |

### Data Resources & Resource Templates

Browsable read-only JSON resources (`resources/list`, `resources/templates/list`, `resources/read`, MIME type `application/json`) are exposed alongside the `ui://` galleries:

- `pik://categories` — cached PIK category tree JSON (`{"categories": [...], "count": N}`).
- `pik://locations` — cached countries and cantons JSON (`{"countries": [...], "count": N}`).
- `pik://watches` — current user's saved watches and unseen event counts (isolated per user in multi-user OAuth mode).
- `pik://watches/{name}` *(resource template)* — single saved watch summary and unseen events for the current user.
- `pik://me/overview` — authenticated seller account overview (profile, credits, inventory counts, quotas, and alerts; returns `[UNAUTHORIZED]` when unauthenticated).
- `pik://listing/{id}` *(resource template)* — hydrated detail JSON (`DetailDoc`) for a single listing by numeric ID.

**Watch Resource Subscriptions:** Clients can subscribe/unsubscribe (`resources/subscribe`, `resources/unsubscribe`) to `pik://watches` or `pik://watches/{name}` to receive `notifications/resources/updated` push notifications whenever `watch_run` detects new or price-changed listings. Subscriptions are isolated per user in multi-user mode and cleaned up automatically on unsubscribe or session close.

### Interactive Photo Galleries (MCP Apps)

`get_listing` and `search_listings` attach MCP App UI metadata (`_meta.ui.resourceUri`) backed by two self-contained `ui://` HTML resources (`text/html;profile=mcp-app`):

- `ui://pik/listing-gallery` — interactive photo carousel, thumbnails, keyboard navigation, price/status badges, key attributes, and "Open on OLX.ba" action.
- `ui://pik/search-gallery` — responsive photo card grid with client-side filtering and cover thumbnails passed via `_meta.pik_thumbnails` (so compact mode still omits image arrays from LLM context).

MCP Apps-capable hosts (e.g. Claude Desktop/Web, ChatGPT, VS Code) render these views inline; CLI clients (Claude Code, Codex) ignore `_meta.ui` and continue using the structured JSON output.

### Progress Notifications

When an MCP client supplies `_meta.progressToken` on a tool call, long-running tools emit monotonically increasing `notifications/progress` updates (with `total` when known and a short status `message`):

- `search_listings` — per page fetched when `all_pages=true` (or multi-target/OR queries) and per listing hydrated when `verify_details=true`, `include_snippets=true`, or detail-level filters/area hydration run.
- `find_deals` — during candidate page collection, candidate hydration, market benchmarking, and top-deal detail verification.
- `watch_run` — per watch evaluated when `all=true`.
- `refresh_listings_bulk`, `auto_refresh_listings`, `update_prices_bulk`, `sync_listings_catalog`, `bulk_lifecycle_listings`, and `set_discounts_bulk` — per listing/SKU processed.

Calls without `_meta.progressToken` skip notification emission with zero overhead.

### Write Tools (40 Tools — Opt-In Only)

Requires `--enable-writes` or `PIK_MCP_ENABLE_WRITES=1` (and `read write` scope when using OAuth):

- **CRUD & Lifecycle:** `create_listing`, `clone_listing` (duplicate into new draft with overrides, `copy_images`, `publish`, `dry_run`, and paid-category/publish `confirm=true` guard), `relist_listing` (one-step unhide/publish/clone-and-publish for expired/finished/hidden listings with `dry_run` and `confirm=true` guard), `update_listing`, `publish_listing`, `finish_listing`, `hide_listing`, `unhide_listing`, `refresh_listing`, `delete_listing` (paid categories require `confirm=true`)
- **Bulk Operations (dry-run by default):** `refresh_listings_bulk`, `auto_refresh_listings` (strictly free-quota, `reserve_free`, `min_age`, `dry_run=true` default), `update_prices_bulk`, `sync_listings_catalog` (SKU-based create/update/finish reconciliation from structured `items` or local `file`, `dry_run=true` default, requires `confirm=true` when applying mutations), `bulk_lifecycle_listings` (`hide`/`unhide`/`finish`/`delete`, `dry_run=true` default, `delete` requires `confirm=true`), `set_discounts_bulk` (`percent` or fixed `price` for 3/7/30 days, `dry_run=true` default, requires `confirm=true`)
- **Images:** `upload_listing_images`, `delete_listing_image`, `set_main_listing_image`
- **Discounts & Sponsorships:** `set_discount` (`confirm=true`), `finish_discount`, `sponsor_listing` (`confirm=true` + live price check)
- **Price Offers (`Ponude`):** `send_offer` (binding, `confirm=true`), `accept_offer` (binding, `confirm=true`), `decline_offer` (destructive, `confirm=true`); keyed by `conversation_id` and audited with `target: "conversation:<id>"`
- **Auction bids (`Aukcije`):** `place_bid` (binding toward the seller, `confirm=true`, annotated destructive and not idempotent; the first bid on an auction reserves the participation fee in PIK credits that `get_auction` shows). The amount has at most 2 decimals and is at least 1 KM. Before sending it re-reads the auction (never cached) and fails closed: it refuses unless the listing is confirmed as an auction with the same ID, the listing is not finished or hidden, the auction shows it is running (status active or an end time in the future, no start time in the future, no unrecognised status), and the amount clears the minimum next bid, the current bid and the start price, stays below the buy-now price and is at most 3 times the highest known price. Refusals are audited as `denied_state` with `target: "listing:<id>"` and the amount in `dry_run_total`. A request that got no HTTP response is reported and audited as `unknown`: check `get_auction` or `list_my_bids` before retrying. Bids on one listing are serialised, and offline mode refuses to bid. Buy-now (`Kupi odmah`) and watching an auction (`Prati aukciju`) are not covered.
- **Saved Conversations (`Spasi razgovor`):** `save_conversation`, `unsave_conversation` (idempotent; read the saved state before and after, audited with `target: "conversation:<id>"`). `list_conversations` also takes `filter: "unread"` (scans up to 10 inbox pages) and `filter: "questions"` (Q&A inbox in `questions[]`).

---

## Authentication, Elicitation & Audit Log

- **Auth resolution order:** `PIK_TOKEN` → `~/.config/pik/auth.json` (or active `--profile`, re-read lazily without restarting MCP) → `PIK_USERNAME` + `PIK_PASSWORD` → interactive MCP `elicitation/create` prompt (disable with `PIK_NO_ELICIT=1`, configure timeout via `PIK_ELICIT_TIMEOUT_MS`).
- **Audit log:** Every write, destructive, or paid MCP tool call — including scope denials, unconfirmed blocks, and `sponsor_listing` dry-run price checks — is appended to `~/.config/pik/audit.jsonl` (`0600`).
- **Query log:** Every MCP tool call (searches, lookups, analytics, watches) is appended as JSONL with `user_id`, `username`, `email`, `client_id`, `tool`, `arguments`, `duration_ms`, and `outcome` to `~/.config/pik/queries.jsonl` (`0600`) and organized by email folder under `~/.config/pik/query-logs/<email>/queries.jsonl` (`0600`, falling back to username/user ID if email is unavailable), plus a live summary line on `stderr` for authenticated remote users.
