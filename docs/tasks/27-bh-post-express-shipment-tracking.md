# Task 27: BH Post Express Local Shipment Tracking (`posta.ba`)

- **Status:** `todo`
- **Area:** OLX.ba / PIK.ba Platform Features
- **Parent:** [Missing Features](../missing-features.md#1-olxba--pikba-platform-features)
- **Related:** Task 22 (shipped: `pik orders track` / `track_order`, built from PIK order data)

## Goal
Build a reliable tracking service/adapter for local OLX / BH Post Express shipments (UPU S10 format, e.g. `EE648027661BA`) that fetches granular local post-office scan events from `posta.ba`, enriches them with OLX.ba order metadata, and gracefully falls back to OLX order status or a multi-carrier aggregator API.

## Scope

### Phase 1: `posta.ba` Endpoint Research & Analysis
- Inspect `https://www.posta.ba/pracenje-posiljaka/?prijemniBroj=EE648027661BA` in a browser with DevTools (`Network` tab).
- Determine how tracking events are loaded:
  - Server-side rendered HTML table with scan statuses, or
  - Background internal AJAX/JSON endpoint.
- Check required request headers, cookies, and any anti-bot/CSRF protection (CSRF token, Cloudflare, CAPTCHA).
- Document the exact URL, HTTP method, required parameters, and response structure.

### Phase 2: Primary `posta.ba` Tracking Module (`internal/core/domain/`, `internal/core/port/`, `internal/adapter/out/bhposta/`)
- Define a carrier tracking port and normalized domain model:
  - `tracking_number` (`string`)
  - `carrier` (`"BH Post Express"`)
  - `current_status` (`string`)
  - `last_updated` (ISO-8601 / RFC3339 timestamp)
  - `events` (ordered list of `{date, location, status, note}`)
- Implement the `posta.ba` client (`FetchTracking(ctx, trackingNumber)`):
  - Send HTTP requests with an appropriate `User-Agent` header and any required headers/cookies discovered in Phase 1.
  - Parse the HTML status table (e.g., `golang.org/x/net/html` or `goquery`) or decode the direct JSON response.
- Add robust error handling for network timeouts, invalid/unknown tracking numbers, and upstream HTML/schema changes.

### Phase 3: OLX.ba Order Context & Fallback (`internal/core/service/`, `internal/adapter/in/cli/orders.go`, `internal/adapter/in/mcp/orders.go`)
- Combine local `posta.ba` scan history with OLX.ba `DeliveryOrder` metadata (order ID, listing, seller, price, `TrackingNumber`).
- Implement fallback logic: when `posta.ba` is temporarily unavailable or fails, return the latest known OLX order status (e.g., *U transportu*) with source provenance.
- Expose tracking via CLI (`pik orders track <id|tracking-number>`) and MCP (`track_order` / `track_shipment`).

### Phase 4: Multi-Carrier Backup API Integration (Alternative / Backup)
- Select a backup tracking aggregator (e.g., **17TRACK** or **TrackingMore**) configurable via API key / environment variable.
- Implement a backup provider behind the same tracking port in case `posta.ba` introduces stricter protections (CAPTCHA/Cloudflare).
- *(Optional)* Support webhook ingestion for push-based status updates without polling.

### Phase 5: Caching, Automated Alerts & Testing
- Add response caching (10–15 minute TTL) to avoid unnecessary load on `posta.ba`.
- Add periodic tracking checks (cron / background runner) with notifications (Telegram / Discord / Email / webhook) when a new scan event appears.
- Test against:
  - Active shipment (`EE648027661BA`)
  - Already delivered shipment
  - Non-existent / malformed tracking number

## Acceptance Criteria
- [ ] `posta.ba` request/response contract (URL, method, headers, HTML/JSON structure) is documented.
- [ ] Primary `posta.ba` adapter parses tracking scans into the normalized domain structure and handles timeouts, invalid codes, and markup changes cleanly.
- [ ] Tracking responses merge OLX.ba order metadata when linked to an order and fall back to OLX order status if `posta.ba` is unavailable.
- [ ] Optional multi-carrier backup provider (17TRACK or TrackingMore) is pluggable via configuration.
- [ ] 10–15 minute caching is enabled and periodic status-change notifications work for new scan events.
- [ ] Unit tests with captured fixtures cover active, delivered, unknown/invalid tracking numbers, cache hits, and OLX fallback behavior.
