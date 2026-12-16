package port

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// DefaultPikBaseURL is the production PIK JSON API base URL.
const DefaultPikBaseURL = "https://api.olx.ba"

// Sentinel errors returned by PikGateway implementations.
var (
	// ErrUnauthorized is returned when authentication is missing or rejected (401).
	ErrUnauthorized = errors.New("PIK API authentication required or rejected")

	// ErrRateLimited is returned when the PIK API returns 429 (Too Many Requests).
	ErrRateLimited = errors.New("rate limited by PIK API")

	// ErrBlocked is returned when the PIK API returns 403 (Forbidden/Banned).
	ErrBlocked = errors.New("blocked by PIK API")

	// ErrNotFound is returned when the PIK API returns 404.
	ErrNotFound = errors.New("resource not found on PIK API")

	// ErrValidation is returned when the PIK API returns 422 (Unprocessable Entity).
	ErrValidation = errors.New("PIK API validation error")

	// ErrServerError is returned when the PIK API returns 5xx.
	ErrServerError = errors.New("PIK API server error")

	// ErrTimeout is returned when a PIK API request exceeds the configured timeout.
	ErrTimeout = errors.New("PIK API request timed out")

	// ErrCacheMiss is returned in --offline mode when the URL is not cached.
	ErrCacheMiss = errors.New("no cached response")

	// ErrElicitationDeclined is returned when an MCP user cancels or declines sign-in.
	ErrElicitationDeclined = errors.New("authentication cancelled by user")

	// ErrElicitationUnavailable is returned when interactive MCP elicitation is disabled or unsupported.
	ErrElicitationUnavailable = errors.New("interactive MCP sign-in is unavailable")
)

// APIError is a structured error returned by PIK API HTTP calls, preserving
// the status code, method, endpoint, and a bounded error snippet alongside a
// sentinel error for errors.Is matching.
type APIError struct {
	Status     int
	Method     string
	Endpoint   string
	Message    string
	Body       string
	RetryAfter time.Duration
	Err        error
}

// Error implements error.
func (e *APIError) Error() string {
	detail := strings.TrimSpace(e.Message)
	if detail == "" {
		detail = strings.TrimSpace(e.Body)
	}
	base := ""
	if e.Err != nil {
		base = e.Err.Error()
	} else if e.Status > 0 {
		base = fmt.Sprintf("PIK API HTTP %d", e.Status)
	} else {
		base = "PIK API request failed"
	}
	if e.Status > 0 && e.Endpoint != "" {
		base = fmt.Sprintf("%s (HTTP %d %s %s)", base, e.Status, e.Method, e.Endpoint)
	} else if e.Endpoint != "" {
		base = fmt.Sprintf("%s (%s %s)", base, e.Method, e.Endpoint)
	}
	if detail != "" {
		return base + ": " + detail
	}
	return base
}

// Unwrap allows errors.Is/As against the underlying sentinel error.
func (e *APIError) Unwrap() error { return e.Err }

// PikGateway is an outbound (driven) port: how the core queries PIK.
type PikGateway interface {
	// SearchAds runs an article search and returns one page plus pagination metadata.
	SearchAds(ctx context.Context, q domain.SearchQuery) (domain.SearchResult, error)
	// Listing returns the full detail of one listing.
	Listing(ctx context.Context, id int) (domain.ListingDetail, error)
	// Categories returns the full category tree.
	Categories(ctx context.Context) ([]domain.Category, error)
	// CategoryAttributes returns the filterable attributes of a category.
	CategoryAttributes(ctx context.Context, categoryID int) ([]domain.CategoryAttribute, error)
	// Locations returns countries with their cantons.
	Locations(ctx context.Context) ([]domain.Country, error)
	// Cities returns the cities of a canton.
	Cities(ctx context.Context, cantonID int) ([]domain.City, error)
	// Brands returns the brands of a category plus selection metadata.
	Brands(ctx context.Context, categoryID int) ([]domain.Brand, domain.BrandMeta, error)
	// Models returns the models of a brand within a category.
	Models(ctx context.Context, categoryID, brandID int) ([]domain.Model, error)
}

// PikDiscoveryGateway is an optional outbound port covering additional
// discovery and seller-browse endpoints on PIK. Separating it from
// PikGateway keeps read-only test doubles simple while allowing adapters to
// detect and use faster bulk/lookup endpoints with graceful fallback.
type PikDiscoveryGateway interface {
	// SuggestCategories returns suggested categories for a keyword.
	SuggestCategories(ctx context.Context, keyword string) ([]domain.CategorySuggestion, error)
	// FindCategories returns categories matching a name with full tree paths.
	FindCategories(ctx context.Context, name string) ([]domain.CategoryMatch, error)
	// CategoryChildren returns direct child categories of a parent category.
	CategoryChildren(ctx context.Context, parentID int) ([]domain.CategoryDetail, error)
	// Category returns metadata and listing rules for a single category.
	Category(ctx context.Context, id int) (domain.CategoryDetail, error)
	// AllCities returns the full country -> canton -> city hierarchy in one call.
	AllCities(ctx context.Context) ([]domain.Country, error)
	// City returns the detailed city record for a single city ID.
	City(ctx context.Context, id int) (domain.CityDetail, error)
	// Countries returns the list of countries with ISO codes.
	Countries(ctx context.Context) ([]domain.Country, error)
	// UserListings returns one page of active listings for a seller username.
	UserListings(ctx context.Context, username string, page int) (domain.SearchResult, error)
}

// PikPublicProfileGateway is an optional outbound port for fetching a public
// user or shop profile by username via GET /users/:username (no auth required).
type PikPublicProfileGateway interface {
	// UserProfile returns the public profile and shop metadata for a username.
	UserProfile(ctx context.Context, username string) (domain.UserProfile, error)
}

// AsPublicProfileGateway returns gateway as PikPublicProfileGateway when supported.
func AsPublicProfileGateway(gateway PikGateway) (PikPublicProfileGateway, bool) {
	pg, ok := gateway.(PikPublicProfileGateway)
	return pg, ok
}

// PikAuthGateway is an optional outbound port covering PIK authentication,
// session management, and authenticated user profile lookup.
type PikAuthGateway interface {
	// Login authenticates with PIK using username/email and password, storing the
	// resulting bearer token in auth.json (0600) and in memory.
	Login(ctx context.Context, username, password, deviceName string) (domain.AuthStatus, error)
	// Logout clears the in-memory token and removes auth.json from disk.
	Logout(ctx context.Context) error
	// AuthStatus inspects the active credential source and, when verify is true
	// and credentials exist, verifies them live against GET /me.
	AuthStatus(ctx context.Context, verify bool) (domain.AuthStatus, error)
	// Me returns the currently authenticated user's profile via GET /me.
	Me(ctx context.Context) (domain.UserProfile, error)
}

// AsAuthGateway returns gateway as PikAuthGateway when supported.
func AsAuthGateway(gateway PikGateway) (PikAuthGateway, bool) {
	ag, ok := gateway.(PikAuthGateway)
	return ag, ok
}

// PikCredentialExchanger is an optional outbound port that exchanges PIK
// username/password credentials for a bearer token and profile without mutating
// the client's global/default authentication state or disk files.
type PikCredentialExchanger interface {
	ExchangeCredentials(ctx context.Context, username, password, deviceName string) (token string, profile domain.UserProfile, err error)
}

// AsCredentialExchanger returns gateway as PikCredentialExchanger when supported.
func AsCredentialExchanger(gateway PikGateway) (PikCredentialExchanger, bool) {
	ce, ok := gateway.(PikCredentialExchanger)
	return ce, ok
}

// PikTokenVerifier is an optional outbound port that validates a PIK
// bearer token against GET /me and returns the associated user profile without
// mutating the client's global/default authentication state or disk files.
type PikTokenVerifier interface {
	VerifyToken(ctx context.Context, token string) (domain.UserProfile, error)
}

// AsTokenVerifier returns gateway as PikTokenVerifier when supported.
func AsTokenVerifier(gateway PikGateway) (PikTokenVerifier, bool) {
	tv, ok := gateway.(PikTokenVerifier)
	return tv, ok
}

// PikTokenLoginGateway is an optional outbound port that signs in with an
// existing PIK bearer token (for accounts created through Google or Facebook,
// which have no PIK password). Implementations verify the token against
// GET /me before saving it to the active profile's auth.json (0600).
type PikTokenLoginGateway interface {
	LoginWithToken(ctx context.Context, token string) (domain.AuthStatus, error)
}

// AsTokenLoginGateway returns gateway as PikTokenLoginGateway when supported.
func AsTokenLoginGateway(gateway PikGateway) (PikTokenLoginGateway, bool) {
	tg, ok := gateway.(PikTokenLoginGateway)
	return tg, ok
}

// ProfileConfigurable is implemented by gateways that support switching the
// active authentication profile (e.g. via --profile or PIK_PROFILE).
type ProfileConfigurable interface {
	SetProfile(profile string) error
}

// ConfigureProfile selects profile on gateway when supported.
func ConfigureProfile(gateway PikGateway, profile string) error {
	if pc, ok := gateway.(ProfileConfigurable); ok {
		return pc.SetProfile(profile)
	}
	return nil
}

// PikProfileGateway is an optional outbound port for listing configured
// authentication profiles on disk.
type PikProfileGateway interface {
	ListProfiles() ([]domain.AuthProfileInfo, error)
}

// AsProfileGateway returns gateway as PikProfileGateway when supported.
func AsProfileGateway(gateway PikGateway) (PikProfileGateway, bool) {
	pg, ok := gateway.(PikProfileGateway)
	return pg, ok
}

// PikAccountGateway is an optional outbound port covering authenticated account
// inventory, posting/refresh quotas, and sponsorship dry-run pricing.
type PikAccountGateway interface {
	// MyListings returns one page of the signed-in user's listings in the given state.
	MyListings(ctx context.Context, state domain.ListingState, page int) (domain.SearchResult, error)
	// ListingLimits returns per-segment posting quotas via GET /listing-limits.
	ListingLimits(ctx context.Context) (domain.ListingLimits, error)
	// RefreshLimits returns free/paid refresh quotas via GET /listing/refresh/limits.
	RefreshLimits(ctx context.Context) (domain.RefreshLimits, error)
	// SponsorPrice computes a dry-run credit cost breakdown via GET /listings/:id/sponsore/price.
	SponsorPrice(ctx context.Context, listingID int, req domain.SponsorPriceRequest) (domain.SponsorPriceBreakdown, error)
}

// AsAccountGateway returns gateway as PikAccountGateway when supported.
func AsAccountGateway(gateway PikGateway) (PikAccountGateway, bool) {
	ag, ok := gateway.(PikAccountGateway)
	return ag, ok
}

// PikWriteGateway is an optional outbound port covering authenticated listing
// CRUD, lifecycle transitions, image management, discounts, and paid sponsorships.
type PikWriteGateway interface {
	// CreateListing creates a new listing (starts in DRAFT status) via POST /listings.
	CreateListing(ctx context.Context, input domain.ListingWriteInput) (domain.ListingMutationResult, error)
	// UpdateListing updates a listing via PUT /listings/:id (first PUT on DRAFT auto-publishes).
	UpdateListing(ctx context.Context, id int, input domain.ListingWriteInput) (domain.ListingMutationResult, error)
	// PublishListing publishes a DRAFT listing via POST /listings/:id/publish.
	PublishListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// DeleteListing permanently deletes a listing via DELETE /listings/:id.
	DeleteListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// FinishListing marks a listing as sold/finished via POST /listings/:id/finish.
	FinishListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// HideListing hides an active listing via POST /listings/:id/hide.
	HideListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// UnhideListing restores a hidden listing via POST /listings/:id/unhide.
	UnhideListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// RefreshListing bumps a listing via PUT /listings/:id/refresh.
	RefreshListing(ctx context.Context, id int) (domain.ListingMutationResult, error)
	// UploadListingImages uploads local image files or remote image URLs via POST /listings/:id/image-upload.
	UploadListingImages(ctx context.Context, id int, sources []string) (domain.ImageUploadResult, error)
	// DeleteListingImage deletes an image by ID via POST /listings/:id/image-delete.
	DeleteListingImage(ctx context.Context, listingID int, imageID string) (domain.ListingMutationResult, error)
	// SetMainListingImage promotes an image to cover photo via POST /listings/:id/image-main.
	SetMainListingImage(ctx context.Context, listingID int, imageID string) (domain.ListingMutationResult, error)
	// SponsorListing purchases sponsorship (spends real PIK credits) via POST /listings/:id/sponsore.
	SponsorListing(ctx context.Context, id int, req domain.SponsorPriceRequest) (domain.ListingMutationResult, error)
	// SetDiscount sets a discounted price in KM via POST /listings/:id/discount.
	SetDiscount(ctx context.Context, id int, req domain.DiscountRequest) (domain.ListingMutationResult, error)
	// FinishDiscount ends an active discount early via POST /listings/:id/discount/finish.
	FinishDiscount(ctx context.Context, id int) (domain.ListingMutationResult, error)
}

// AsWriteGateway returns gateway as PikWriteGateway when supported.
func AsWriteGateway(gateway PikGateway) (PikWriteGateway, bool) {
	wg, ok := gateway.(PikWriteGateway)
	return wg, ok
}

// PikMessagingGateway is an optional outbound port covering authenticated
// buyer-seller direct message conversations.
type PikMessagingGateway interface {
	// ListConversations returns one page of direct message conversations.
	// filter may be "" / "inbox" (GET /conversations), "saved" (GET /conversations/saved),
	// "unread" (inbox pages filtered client-side) or "questions" (Q&A inbox, GET /user/questions).
	// When query is non-empty, searches conversations via GET /conversations/search?q=.
	ListConversations(ctx context.Context, filter string, query string, page int) (domain.ConversationList, error)
	// ListMessages returns one page of messages in a conversation via GET /conversations/:id/messages.
	ListMessages(ctx context.Context, conversationID int, page int) (domain.MessageThread, error)
	// SendMessage sends a direct message via POST /message.
	SendMessage(ctx context.Context, input domain.SendMessageInput) (domain.DirectMessage, error)
	// MarkConversationSeen marks a conversation as read via POST /conversations/:id/seen.
	MarkConversationSeen(ctx context.Context, conversationID int) error
}

// PikConversationSaveGateway is an optional outbound port for saving and
// unsaving direct message conversations ("Spasi razgovor").
type PikConversationSaveGateway interface {
	// SetConversationSaved saves (saved=true) or unsaves a conversation and
	// reports the state read back afterwards. It is idempotent.
	SetConversationSaved(ctx context.Context, conversationID int, saved bool) (domain.ConversationSaveResult, error)
}

// AsConversationSaveGateway returns gateway as PikConversationSaveGateway when supported.
func AsConversationSaveGateway(gateway PikGateway) (PikConversationSaveGateway, bool) {
	sg, ok := gateway.(PikConversationSaveGateway)
	return sg, ok
}

// AsMessagingGateway returns gateway as PikMessagingGateway when supported.
func AsMessagingGateway(gateway PikGateway) (PikMessagingGateway, bool) {
	mg, ok := gateway.(PikMessagingGateway)
	return mg, ok
}

// PikQAGateway is an optional outbound port covering public listing questions
// and seller replies (pitanja).
type PikQAGateway interface {
	// ListListingQuestions returns one page of public questions for a listing
	// via GET /listings/:id/questions.
	ListListingQuestions(ctx context.Context, listingID int, page int) (domain.ListingQuestionsPage, error)
	// PostListingQuestion posts a new public question (ParentID == 0) or a
	// seller reply (ParentID > 0) via POST /listings/:id/questions.
	PostListingQuestion(ctx context.Context, input domain.PostQuestionInput) (domain.ListingQuestion, error)
}

// AsQAGateway returns gateway as PikQAGateway when supported.
func AsQAGateway(gateway PikGateway) (PikQAGateway, bool) {
	qg, ok := gateway.(PikQAGateway)
	return qg, ok
}

// PikFavoritesGateway is an optional outbound port covering OLX.ba's native
// saved/bookmarked listings (spašeni oglasi) and followed sellers (spašeni korisnici).
type PikFavoritesGateway interface {
	// SavedListings returns one page of the signed-in user's saved listings via GET /saved-listings.
	SavedListings(ctx context.Context, page int) (domain.SearchResult, error)
	// SaveListing bookmarks a listing via POST /listings/:id/save (idempotent).
	SaveListing(ctx context.Context, listingID int) (domain.FavoriteMutationResult, error)
	// RemoveSavedListing removes a listing bookmark via POST /listings/:id/delete-save (idempotent).
	RemoveSavedListing(ctx context.Context, listingID int) (domain.FavoriteMutationResult, error)
	// FollowedSellers returns one page of followed/saved sellers via GET /saved-users.
	FollowedSellers(ctx context.Context, page int) (domain.FollowedSellersPage, error)
	// FollowSeller follows/saves a seller by username or numeric user ID via POST /users/:user/save (idempotent).
	FollowSeller(ctx context.Context, usernameOrID string) (domain.FavoriteMutationResult, error)
	// UnfollowSeller unfollows/removes a saved seller by username or numeric user ID via POST /users/:user/delete-save (idempotent).
	UnfollowSeller(ctx context.Context, usernameOrID string) (domain.FavoriteMutationResult, error)
}

// AsFavoritesGateway returns gateway as PikFavoritesGateway when supported.
func AsFavoritesGateway(gateway PikGateway) (PikFavoritesGateway, bool) {
	fg, ok := gateway.(PikFavoritesGateway)
	return fg, ok
}

// PikNotificationsGateway is an optional outbound port covering the signed-in
// user's OLX.ba account notifications (obavještenja).
type PikNotificationsGateway interface {
	// ListNotifications returns one page via GET /notifications. cursor is a
	// previous page's NextCursor; "" returns the newest page.
	ListNotifications(ctx context.Context, cursor string) (domain.NotificationsPage, error)
	// DeleteNotification deletes one notification by UUID via POST /notifications/delete.
	DeleteNotification(ctx context.Context, id string) (domain.NotificationMutationResult, error)
	// ClearReadNotifications deletes every read notification via POST /notifications/delete-read.
	ClearReadNotifications(ctx context.Context) (domain.NotificationMutationResult, error)
}

// AsNotificationsGateway returns gateway as PikNotificationsGateway when supported.
func AsNotificationsGateway(gateway PikGateway) (PikNotificationsGateway, bool) {
	ng, ok := gateway.(PikNotificationsGateway)
	return ng, ok
}

// PikReviewsGateway is an optional outbound port covering public seller and
// buyer review history (dojmovi).
type PikReviewsGateway interface {
	// UserReviews returns one page of public reviews for username via
	// GET /users/:username/feedbacks. rating may be "" (all), "positive",
	// "neutral", or "negative".
	UserReviews(ctx context.Context, username string, rating string, page int) (domain.UserReviewsPage, error)
}

// AsReviewsGateway returns gateway as PikReviewsGateway when supported.
func AsReviewsGateway(gateway PikGateway) (PikReviewsGateway, bool) {
	rg, ok := gateway.(PikReviewsGateway)
	return rg, ok
}

// PikOrdersGateway is an optional outbound port covering OLX Delivery
// (Brza dostava) orders, tracking status, and order confirmation/cancellation.
type PikOrdersGateway interface {
	// ListOrders returns one page of OLX Delivery orders via GET /delivery.
	// q.Role ("", "buying", "selling") is sent to the API; State, Courier,
	// Payment and Query are applied client-side over the scanned pages.
	ListOrders(ctx context.Context, q domain.OrderListQuery) (domain.OrdersPage, error)
	// GetOrder fetches a single delivery order by ID.
	GetOrder(ctx context.Context, orderID int) (domain.DeliveryOrder, error)
	// TrackOrder returns the shipment view (`Prati pošiljku`) of an order,
	// built from PIK's own order status history. It is the seam for richer
	// courier scan sources (roadmap task 27).
	TrackOrder(ctx context.Context, orderID int) (domain.OrderTracking, error)
	// ConfirmOrder accepts/confirms an incoming order via POST /delivery/:id/confirm.
	ConfirmOrder(ctx context.Context, orderID int) (domain.OrderMutationResult, error)
	// CancelOrder cancels an order via POST /delivery/:id/cancel.
	CancelOrder(ctx context.Context, orderID int, reason string) (domain.OrderMutationResult, error)
}

// AsOrdersGateway returns gateway as PikOrdersGateway when supported.
func AsOrdersGateway(gateway PikGateway) (PikOrdersGateway, bool) {
	og, ok := gateway.(PikOrdersGateway)
	return og, ok
}

// PikOffersGateway is an optional outbound port covering OLX.ba price offers
// ("Ponude"). OLX scopes offers to a buyer-seller conversation, so every call
// is keyed by conversation ID.
type PikOffersGateway interface {
	// ListOffers returns the offers known for one conversation via
	// GET /conversations/:id/offer.
	ListOffers(ctx context.Context, conversationID int) (domain.ConversationOffers, error)
	// SendOffer submits a binding price offer inside a conversation.
	SendOffer(ctx context.Context, input domain.CreateOfferInput) (domain.OfferMutationResult, error)
	// AcceptOffer accepts the pending offer of a conversation.
	AcceptOffer(ctx context.Context, conversationID int) (domain.OfferMutationResult, error)
	// DeclineOffer declines the pending offer of a conversation.
	DeclineOffer(ctx context.Context, conversationID int) (domain.OfferMutationResult, error)
}

// AsOffersGateway returns gateway as PikOffersGateway when supported.
func AsOffersGateway(gateway PikGateway) (PikOffersGateway, bool) {
	og, ok := gateway.(PikOffersGateway)
	return og, ok
}

// PikAuctionsGateway is an optional outbound port covering OLX.ba auctions
// ("Aukcije"): browsing auctions, reading one auction's bidding state and bid
// history, the authenticated user's own bids, and placing a binding bid.
type PikAuctionsGateway interface {
	// SearchAuctions returns one page of auctions matching the
	// olx.ba/aukcije filters. Public.
	SearchAuctions(ctx context.Context, q domain.AuctionSearchQuery) (domain.AuctionsPage, error)
	// GetAuction returns the live bidding state and bid history of one
	// auction listing. Public; never served from the cache.
	GetAuction(ctx context.Context, listingID int) (domain.Auction, error)
	// ListMyBids returns the auctions the authenticated user has bid on.
	ListMyBids(ctx context.Context, page int) (domain.MyBidsPage, error)
	// PlaceBid submits a binding bid. The first bid on an auction also
	// reserves the participation fee in PIK credits.
	PlaceBid(ctx context.Context, input domain.PlaceBidInput) (domain.BidResult, error)
}

// AsAuctionsGateway returns gateway as PikAuctionsGateway when supported.
func AsAuctionsGateway(gateway PikGateway) (PikAuctionsGateway, bool) {
	ag, ok := gateway.(PikAuctionsGateway)
	return ag, ok
}

// PikPromotionsGateway is an optional outbound port covering the
// authenticated user's sponsorships ("Promocije"): active, scheduled, and
// finished. It is read-only; buying a sponsorship stays on PikWriteGateway.
type PikPromotionsGateway interface {
	// ListPromotions returns one page of promotions in state "active",
	// "scheduled", or "finished".
	ListPromotions(ctx context.Context, state string, page int) (domain.PromotionsPage, error)
}

// AsPromotionsGateway returns gateway as PikPromotionsGateway when supported.
func AsPromotionsGateway(gateway PikGateway) (PikPromotionsGateway, bool) {
	pg, ok := gateway.(PikPromotionsGateway)
	return pg, ok
}

// PikAnalyticsGateway is an optional outbound port covering authenticated
// per-listing engagement analytics and PIK credit ledger transaction history.
type PikAnalyticsGateway interface {
	// ListingAnalytics returns engagement analytics for a listing via GET /listings/:id/analytics.
	ListingAnalytics(ctx context.Context, listingID int) (domain.ListingAnalytics, error)
	// CreditTransactions returns one page of PIK credit ledger entries via GET /credit-logs.
	CreditTransactions(ctx context.Context, page int) (domain.CreditTransactionsPage, error)
}

// AsAnalyticsGateway returns gateway as PikAnalyticsGateway when supported.
func AsAnalyticsGateway(gateway PikGateway) (PikAnalyticsGateway, bool) {
	ag, ok := gateway.(PikAnalyticsGateway)
	return ag, ok
}

// PikShopsGateway is an optional outbound port covering the public PIK
// Shops directory and shop-name search.
type PikShopsGateway interface {
	// SearchShops returns one page of PIK Shops: a name search via
	// GET /shops/search?q=&city_id=&page= when q.Query is set, otherwise the
	// unfiltered directory via GET /shops?page=.
	SearchShops(ctx context.Context, q domain.ShopSearchQuery) (domain.ShopsPage, error)
}

// AsShopsGateway returns gateway as PikShopsGateway when supported.
func AsShopsGateway(gateway PikGateway) (PikShopsGateway, bool) {
	sg, ok := gateway.(PikShopsGateway)
	return sg, ok
}

// PikPhoneGateway is an optional outbound port for the gated seller phone
// number shown behind OLX.ba's "Prikaži broj" button.
type PikPhoneGateway interface {
	// RevealListingPhone returns the phone number of a listing's seller, or
	// a status explaining why none is shown. Requires login.
	RevealListingPhone(ctx context.Context, listingID int) (domain.ListingPhone, error)
}

// AsPhoneGateway returns gateway as PikPhoneGateway when supported.
func AsPhoneGateway(gateway PikGateway) (PikPhoneGateway, bool) {
	pg, ok := gateway.(PikPhoneGateway)
	return pg, ok
}

// Credentials holds user-supplied PIK sign-in credentials from interactive prompts.
type Credentials struct {
	Username string
	Password string
}

// ElicitorFunc requests PIK credentials interactively (e.g. via MCP elicitation/create).
type ElicitorFunc func(ctx context.Context, message string) (Credentials, error)

type elicitorContextKey struct{}

// WithElicitor attaches an interactive credential elicitor to ctx for authenticated requests.
func WithElicitor(ctx context.Context, fn ElicitorFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, elicitorContextKey{}, fn)
}

// ElicitorFromContext returns the credential elicitor attached to ctx, if any.
func ElicitorFromContext(ctx context.Context) (ElicitorFunc, bool) {
	if ctx == nil {
		return nil, false
	}
	fn, ok := ctx.Value(elicitorContextKey{}).(ElicitorFunc)
	return fn, ok && fn != nil
}

// RequestAuth carries per-request PIK authentication context (used by
// multi-user MCP OAuth so each user's requests run strictly under their own
// PIK token without falling back to the host's configured credentials).
type RequestAuth struct {
	UserID      string
	BearerToken string
	Username    string
	Email       string
	Strict      bool
	RequireAuth bool
	// Renew, when set on a Strict per-user session, is invoked at most once
	// after an HTTP 401 to obtain a fresh PIK bearer token for this user.
	Renew func(ctx context.Context, failedToken string) (string, error)
}

type requestAuthContextKey struct{}

// WithRequestAuth attaches per-request PIK credentials to ctx.
func WithRequestAuth(ctx context.Context, auth RequestAuth) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestAuthContextKey{}, auth)
}

// RequestAuthFromContext returns the per-request PIK credentials attached to ctx, if any.
func RequestAuthFromContext(ctx context.Context) (RequestAuth, bool) {
	if ctx == nil {
		return RequestAuth{}, false
	}
	auth, ok := ctx.Value(requestAuthContextKey{}).(RequestAuth)
	return auth, ok
}

type noCacheContextKey struct{}

// WithNoCache marks ctx so cache-capable gateways bypass disk cache reads and
// fetch live responses from PIK (while still honoring explicit Offline mode).
func WithNoCache(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, noCacheContextKey{}, true)
}

// NoCacheFromContext reports whether ctx requests bypassing cached reads.
func NoCacheFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(noCacheContextKey{}).(bool)
	return v
}

// FetchRecord captures when an HTTP/gateway response was actually fetched and
// whether it came from the local response cache.
type FetchRecord struct {
	URL       string
	FetchedAt time.Time
	FromCache bool
}

// FetchTracker records fetch timestamps across concurrent gateway calls within
// a single MCP or service invocation.
type FetchTracker struct {
	mu      sync.Mutex
	records []FetchRecord
}

type fetchTrackerContextKey struct{}

// WithFetchTracker attaches a FetchTracker to ctx so cache-aware gateways can
// report when responses were fetched and whether they were served from cache.
func WithFetchTracker(ctx context.Context) (context.Context, *FetchTracker) {
	if ctx == nil {
		ctx = context.Background()
	}
	if existing, ok := ctx.Value(fetchTrackerContextKey{}).(*FetchTracker); ok && existing != nil {
		return ctx, existing
	}
	t := &FetchTracker{}
	return context.WithValue(ctx, fetchTrackerContextKey{}, t), t
}

// RecordFetch appends a fetch observation to the FetchTracker on ctx, if any.
func RecordFetch(ctx context.Context, rawURL string, fetchedAt time.Time, fromCache bool) {
	if ctx == nil {
		return
	}
	t, ok := ctx.Value(fetchTrackerContextKey{}).(*FetchTracker)
	if !ok || t == nil {
		return
	}
	t.mu.Lock()
	t.records = append(t.records, FetchRecord{
		URL:       rawURL,
		FetchedAt: fetchedAt.UTC(),
		FromCache: fromCache,
	})
	t.mu.Unlock()
}

// LatestForSubstring returns the most recent FetchRecord whose URL contains sub.
func (t *FetchTracker) LatestForSubstring(sub string) (FetchRecord, bool) {
	if t == nil {
		return FetchRecord{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.records) - 1; i >= 0; i-- {
		if sub == "" || strings.Contains(t.records[i].URL, sub) {
			return t.records[i], true
		}
	}
	return FetchRecord{}, false
}

// Latest returns the most recent FetchRecord recorded on t.
func (t *FetchTracker) Latest() (FetchRecord, bool) {
	return t.LatestForSubstring("")
}

// HTTPOptions configure base URL, pacing, retries and the response cache of an
// adapter that supports them.
type HTTPOptions struct {
	BaseURL     string
	Timeout     time.Duration
	RPS         float64
	SearchRPS   float64
	ListingRPS  float64
	Concurrency int
	CacheDir    string
	CacheTTL    time.Duration
	NoCache     bool
	Offline     bool
	Verbose     bool
	Log         io.Writer
	MaxRetries  int
	Profile     string
}

// DefaultBaseURL returns PIK_BASE_URL when set, otherwise DefaultPikBaseURL.
func DefaultBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("PIK_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return DefaultPikBaseURL
}

// DefaultHTTPOptions returns the default transport pacing:
// 1.25 RPS (burst 3) for /search, 2.5 RPS (burst 4) for /listings/:id,
// 2.5 RPS general default, four in flight, endpoint-aware caching, and five
// retries with backoff.
func DefaultHTTPOptions() HTTPOptions {
	return HTTPOptions{
		BaseURL:     DefaultBaseURL(),
		Timeout:     20 * time.Second,
		RPS:         2.5,
		Concurrency: 4,
		CacheTTL:    15 * time.Minute,
		MaxRetries:  5,
		Log:         io.Discard,
	}
}

// LatencyLogConfigurable is implemented by gateways that can emit per-request
// HTTP latency telemetry without overriding other transport options.
type LatencyLogConfigurable interface {
	SetLatencyLog(w io.Writer)
}

// ConfigureLatencyLog enables HTTP latency logging on gateway when supported.
func ConfigureLatencyLog(gateway PikGateway, w io.Writer) {
	if c, ok := gateway.(LatencyLogConfigurable); ok {
		c.SetLatencyLog(w)
	}
}

// Configurable is implemented by gateways whose transport can be tuned per
// command invocation (cache directory, rate, timeout, verbosity).
type Configurable interface {
	Configure(HTTPOptions)
}

// Configure applies opts to gateway when supported; it is a no-op otherwise,
// so test doubles and alternative adapters stay simple.
func Configure(gateway PikGateway, opts HTTPOptions) {
	if c, ok := gateway.(Configurable); ok {
		c.Configure(opts)
	}
}

// URLExplainer is implemented by gateways that can render the exact HTTP
// request for a search query, for --explain.
type URLExplainer interface {
	SearchURL(q domain.SearchQuery) string
}

// ExplainSearch returns the resolved URL when the gateway can explain it.
func ExplainSearch(gateway PikGateway, q domain.SearchQuery) (string, bool) {
	if e, ok := gateway.(URLExplainer); ok {
		return e.SearchURL(q), true
	}
	return "", false
}
