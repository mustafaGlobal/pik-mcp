# Missing Features & Roadmap Gaps

This document tracks features not yet implemented in `pik-mcp` (as of `v0.3.0`), grouped by platform coverage, CLI/MCP parity, MCP protocol capabilities, and operational support. Each item links to a self-contained task under [`docs/tasks/`](tasks/README.md).

---

## 1. OLX.ba / PIK.ba Platform Features

The outbound gateway ports (`internal/core/port/pik.go`, `internal/adapter/out/pik/`) cover core OLX.ba platform capabilities: search, taxonomy/discovery, public profiles, account quotas, listing CRUD/media/discounts/sponsorships, direct messaging, public listing Q&A (`pitanja`), native favorites/followed sellers, account notifications (`Obavještenja`), public seller/buyer reviews (`dojmovi`), OLX Delivery (`Brza dostava`) orders with shipment tracking and active/finished/courier/payment/search filters, price offers (`Ponude`), auctions (`Aukcije`), promotion (sponsorship) history (`Promocije`), per-listing analytics, and PIK credit transaction history.

The following high-value platform features are available in the live OLX.ba / PIK.ba web UI (verified via authenticated browser inspection) and are planned for `pik-mcp`:

### Deliberately Omitted / Out of Scope

To keep the MCP tool surface focused (already 94 tools) and avoid high-risk, redundant, or UI-only flows, the following OLX.ba web features were inspected and **intentionally excluded** from the roadmap:

- **Native Saved Searches (`Spašene pretrage`) & Custom Bookmark Lists (`Liste spašenih oglasa`):** Redundant with `pik watch` (which already provides richer filtering, price history, and alerts) and `pik favorites`; adding a second saved-search model and folder CRUD would confuse both users and LLMs.
- **Conversation Tags (`Oznake`):** UI-only chat organization with low value for CLI/MCP workflows.
- **Shopping Cart (`Korpa`) & Buyer Order Checkout (`Naruči`):** Placing real financial/delivery commitments is safer in the OLX.ba UI where the user visually verifies address, shipping fee, and payment method. Auction bids (`place_bid`) are the one binding purchase step covered: a bid carries no address, shipping or payment choice, and the tool re-reads the auction, fails closed on anything it cannot confirm, bounds the amount against the auction's own prices, needs `confirm=true`/`--yes`, and is audited.
- **Auction buy-now (`Kupi odmah`) & watching an auction (`Prati aukciju`):** Buy-now is a checkout (see above). Watching duplicates `pik watch`, and the watch route of the auctions page has not been inspected.
- **Account Settings, Profile Editing, Addresses & Sessions (`Postavke`):** One-off account administration (editing personal info/avatar, toggling privacy/notification switches, managing saved addresses, revoking device sessions, GDPR export, account deletion, linked accounts) adds tool bloat and can trigger phone/email re-verification.
- **Blocked Users (`Blokirani korisnici`) & Reporting Listings (`Prijavi oglas`):** Rare moderation actions better performed directly in the UI.
- **Leaving Reviews (`Dojmovi` write):** Permanent public reputation action best completed manually after delivery (reading seller reviews remains supported via `UserReviews`).
- **Keyed tracking aggregators (17TRACK, TrackingMore) & shipment scan alerts:** `pik track` reads posta.ba (opt-in, `PIK_BHPOSTA_TRACKING=1`) and falls back to the OLX.ba order status. A paid, keyed aggregator would send users' tracking numbers to a third party, and periodic scan alerts belong with the server-side watch scheduler rather than a tracking-only poller.
- **Native `AI pretraga`:** Redundant for `pik-mcp`, since the MCP client LLM already translates natural language into deterministic `search_ads` filters.

---

## 2. CLI vs. MCP Feature Parity

All core CLI capabilities now have MCP tool parity across search, discovery, watches, account reads, and seller write automation (including `refresh_listings_bulk`, `auto_refresh_listings`, `update_prices_bulk`, `sync_listings_catalog`, `bulk_lifecycle_listings`, and `set_discounts_bulk`).

---

## 3. MCP Protocol Capabilities

All core MCP protocol primitives are now implemented: 94 tools, 4 built-in prompts (`internal/adapter/in/mcp/prompts.go`), 4 `pik://` data resources plus the `pik://listing/{id}` and `pik://watches/{name}` templates (`internal/adapter/in/mcp/resources.go`), 2 `ui://` photo-gallery resources (`internal/adapter/in/mcp/ui.go`), `notifications/progress` updates (`internal/adapter/in/mcp/progress.go`), and per-user watch resource subscriptions (`resources/subscribe`, `resources/unsubscribe`, `notifications/resources/updated` in `internal/adapter/in/mcp/subscriptions.go`).

---

## 4. Platform & Operational Gaps

All planned platform & operational tasks are now implemented (Windows watch service & PowerShell completions, opt-in server-side multi-user MCP watch scheduler, and `pik login --token` / guided social-login token auth).
