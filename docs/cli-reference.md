# CLI Reference

This guide covers advanced CLI workflows, derived filters, bulk seller operations, catalog sync, auto-refresh scheduling, and the background watch service. Run `pik <command> --help` for the authoritative flag list of any command.

---

## Output, Formatting & HTTP Controls

Every data-returning command supports machine-readable output:

| Flag | Description |
| :--- | :--- |
| `--json` | Schema v1 JSON document with stable field names and unformatted numbers. |
| `--jsonl` / `--ndjson` | One JSON object per line (streaming-friendly). |
| `--fields a,b,c` | Project specific fields (supports nested paths like `price.amount` or `attributes.ram`, and derived `age`). |
| `--out FILE` | Write output to a file; format is inferred from `.json`, `.jsonl`, `.csv`, `.tsv` (override with `--format`). |
| `--slim` | Omit null/empty fields, image URLs, and per-item `schema_version` in JSON/JSONL. |
| `--open` / `--copy-link` | Open the first result in your browser or copy its URL to the clipboard. |
| `--no-color`, `--no-link`, `--wide`, `-q` | Disable ANSI colors (`NO_COLOR` also honored), omit the `LINK` column/URL, prevent column truncation, or quiet `stderr`. |

HTTP pacing, retries, and disk caching (15 min default TTL):

| Flag / Env | Default | Description |
| :--- | :--- | :--- |
| `--rps` | `2` | Requests per second. |
| `--concurrency` | `2` | Concurrent requests (hard cap `4`). |
| `--timeout` | `20s` | Per-request timeout. |
| `--cache DIR` | XDG cache | Response cache directory. |
| `--cache-ttl` | `15m` | Cache entry lifetime. |
| `--no-cache` | `false` | Bypass disk cache. |
| `--offline` | `false` | Serve strictly from cached responses. |
| `-v, --verbose` | `false` | Log HTTP requests and 429 retries to `stderr`. |
| `PIK_BASE_URL` | `https://api.olx.ba` | Override API base URL (useful for testing/proxies). |

---

## Search, Derived Filters & Comparison

Search defaults to available listings (`--include-sold` adds sold/reserved rows with a `SOLD` flag; `--only-sold` keeps only those). Attribute codes and values are validated against the category schema — unknown codes or values exit non-zero and list accepted options. Default human search tables display a compact relative `AGE` column (`<1h`, `3h`, `2d`, `4m`, `1y`) derived from `created_at` (pass `--fields ...,created_at` for `DATE` or `--fields ...,age` in custom layouts; `--json`, `--jsonl`, and default CSV keep `created_at` untouched).

When `--limit N` is set without client-side sorting, facets, or detail-level filters, pagination stops early once `N` matching rows are collected; truncated runs report `showing <returned> of <matched> matching ads (--limit N)` in the human footer/`stderr` and populate `meta.matched`, `meta.returned`, `meta.limited`, and `meta.limit` in JSON output.

### General & Vehicle Filters
- `--min-year` / `--max-year`, `--min-km` / `--max-km`, `--min-power` / `--max-power`
- `--fuel`, `--transmission`, `--seller-type`, `--min-photos`
- `--desc-contains`, `--desc-excludes`, `--exclude-title`, `--exclude-brand`, `--exclude-model`, `--exclude-foreign`, `--require`
- `--near <city|lat,lon>` + `--radius <km>` + `--sort-by distance`
- `--budget-eur <amount>` + `--currency EUR`, `--show-discounts`, `--facets brand,fuel,year`, `--count`, `--fast-count`, `--hydrate-top <N>`, `--explain`
- `--dedupe=off --show-duplicates` (disable default deduplication)

### Real-Estate Filters & Unit Pricing
- `--has-price` (exclude "Po dogovoru" / unspecified prices)
- `--strict-city` (filter out listings whose actual city doesn't match the requested city)
- `--exclude-noise` (exclude parking/garage/agency-noise matches)
- `--dedupe-cross-seller` (collapse duplicate agency re-posts)
- Derived `area_m2` and `price_per_m2` columns (`--sort-by price_per_m2`, `pik deals --per-unit m2`)

### Tech & Electronics Derived Filters
Parsed from listing titles and attributes for laptops, PCs, and electronics:
- `--min-ram` / `--max-ram` (GB)
- `--min-ssd` (GB)
- `--cpu` (vendor/tier/model, e.g. `i5`, `i7`, `ryzen 5`, `m2`)
- `--min-cpu-gen` (e.g. `10` for Intel 10th+ gen)
- `--ram-type` (e.g. `ddr4`, `ddr5`, `lpddr5`)

### Full Exports & Resumable Hydration

```bash
# Export all pages with hydrated details to JSONL
pik search -c 18 --canton 3 --all --details --out cars.jsonl

# Hydrate listing IDs from stdin and resume an interrupted export
cat ids.txt | pik show --ids-file - --jsonl --out details.jsonl --resume
```

### Inspecting Listings (`pik show`)
Standard human output displays the canonical article URL (`Link         https://olx.ba/artikal/<id>`), and `--no-link` omits the URL across standard, `--summary`, and `--compact` modes. Human output omits undeclared (`— (not declared)`) attribute rows by default and prints a count hint; pass `--show-undeclared` (`--all-attributes`) to print all category attributes (`--equipment-specified` remains as a backwards-compatible alias).

```bash
# Concise triage cards (key specs, papers, declared equipment on one line, trimmed description)
pik show --summary 80511083 80511901 80512345

# One-line-per-listing comparison table
pik show --compact 80511083 80511901

# Full detail including all undeclared category checkboxes
pik show --show-undeclared 80511083
```

### Side-by-Side Comparison

```bash
pik compare 80511083 80511901 80512345 --only-diff --near Sarajevo --currency EUR
cat ids.txt | pik compare --ids-file - --json
```

---

## Saved Watches, Price History & Background Service

```bash
# Create, inspect, and run saved watches
pik watch add tuzla-cars --search "-c 18 --canton 3 --price-to 9780 --fuel benzin" --min-discount 15
pik watch list
pik watch run tuzla-cars --json
pik watch run --all --interval 15m --webhook https://ntfy.sh/my-pik-alerts --desktop
pik watch run tuzla-cars --exec 'echo "$PIK_EVENT_KIND: $PIK_LISTING_TITLE ($PIK_LISTING_PRICE KM)"'

# Price history & maintenance
pik watch history 80511083
pik watch history tuzla-cars --since 30d --json
pik watch prune --older-than 90d
pik watch rm tuzla-cars
```

### Managed Background Service (`systemd` / `launchd`)

Install a user-level background service so watches run continuously without keeping a terminal open:

```bash
# Preview generated unit/plist files first
pik watch service install --interval 15m --webhook https://ntfy.sh/my-pik-alerts --dry-run

# Install and enable
pik watch service install --interval 15m --webhook https://ntfy.sh/my-pik-alerts --desktop

# Inspect status, stream logs, or uninstall
pik watch service status
pik watch service logs --follow
pik watch service remove
```

Supported webhook formats (`--webhook-format`): `auto`, `json`, `ntfy`, `discord`, `telegram`.

---

## Seller Automation: Bulk Ops, Catalog Sync & Auto-Refresh

> **Note:** On PIK, the first `PUT` (`pik listings update`) on a `DRAFT` listing automatically publishes it to `active`.

### Listing Cloning & One-Step Relisting
Duplicate an existing listing into a new draft (optionally overriding fields, copying images, or publishing) or relist an expired/finished/hidden listing in one step:

```bash
# Dry-run preview of mapped fields, attributes, and estimated category fee
pik listings clone 80511083 --title "ThinkPad T14 Gen 2" --price 1190 --copy-images --dry-run

# Clone, re-upload source images, and publish (requires --yes for paid categories)
pik listings clone 80511083 --copy-images --publish --yes

# One-step relist (unhides hidden, publishes drafts, or clones-and-publishes expired/finished listings)
pik listings relist 80511083 --dry-run
pik listings relist 80511083 --yes
```

### Bulk Operations
Listing mutation commands (`refresh`, `update`, `hide`, `unhide`, `finish`, `delete`, `discount set`) support bulk targeting via `--all`, `--ids-file <file|->`, or `--batch <file>` with `--dry-run`, `--stop-on-error`, and `--report <file.jsonl>`.

```bash
pik listings refresh --all --dry-run
pik listings hide --ids-file inactive-ids.txt --yes --report hide-report.jsonl
```

### Catalog Sync (`pik listings sync`)
Synchronize a local CSV, JSON, or JSONL inventory sheet against your PIK listings by SKU:

```bash
# Preview create/update/finish diff without mutating anything
pik listings sync --file catalog.csv --dry-run

# Apply changes, publish new drafts, and write a per-item JSONL report
pik listings sync --file catalog.csv --publish --yes --report sync-report.jsonl
```

### Quota-Aware Auto-Refresh Scheduler
Automatically bumps eligible active listings **strictly within your free refresh quota** (never spends paid credits):

```bash
# Single pass (great for cron/systemd timers)
pik listings auto-refresh --once --min-age 24h --reserve-free 1 --dry-run

# Continuous daemon with active local time window and webhook alerts
pik listings auto-refresh --interval 4h --min-age 48h --window 08:00-21:00 --webhook https://ntfy.sh/my-pik
```

---

## OLX Delivery Orders (`Narudžbe`)

```bash
# List orders; filters combine (AND)
pik orders list --role selling                 # all | buying (outgoing) | selling (incoming)
pik orders list --state active                 # all | active | finished (delivered, returned, cancelled)
pik orders list --courier bhp                  # all | bhp (BH Post Express) | a2b | flex (Moja dostava)
pik orders list --payment cod                  # all | card | cod (cash on delivery)
pik orders list -q EE648027661BA               # order ID, code, tracking number, listing title, buyer/seller (max 100 chars)

# Follow a shipment (Prati pošiljku): stage, courier, tracking number, courier link, milestones
pik orders track <order-id>                    # --json
pik orders show <order-id>
```

`--state`, `--courier`, `--payment` and `-q` are applied client-side: `pik` reads pages of orders (`GET /delivery`) one by one and pages the matches itself (20 per page, `--page` up to 10000). It stops at the last page, after 20 pages, or once it has enough matches for the requested page, so a filtered list costs up to 20 requests. When it stops early the output says so (`"truncated": true` in JSON, a note on stderr with `--jsonl`) and the total and page count are lower bounds. `show` and `track` look orders up in the same first 20 pages. An order with no courier or no known payment method never matches those filters. Courier labels other than `bhp` and the payment fields are not yet confirmed from real orders, so the courier filter also matches the carrier name. `track` only prints the courier link when it is an `http(s)` URL; detailed courier scan events are not included.

## Multi-Account Profiles

```bash
pik login --profile shop
pik --profile shop my-listings --state active
PIK_PROFILE=shop pik limits
pik auth profiles
pik logout --profile shop
```

Default credentials live in `~/.config/pik/auth.json` (`0600`); named profiles live in `~/.config/pik/profiles/<name>.json` (`0600`). Raw passwords are never written to disk.
