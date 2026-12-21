package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

func TestMCPAppUIResourcesAndToolMetadata(t *testing.T) {
	gw := &stubGateway{
		result: domain.SearchResult{
			Ads: []domain.Ad{
				{
					ID:        555,
					Title:     "Golf 7 2.0 TDI",
					Price:     18500,
					Available: true,
					Status:    "active",
					Images:    []string{"https://cdn.olx.ba/555-cover.jpg", "https://cdn.olx.ba/555-2.jpg"},
				},
			},
			Meta: domain.SearchMeta{Total: 1, LastPage: 1, CurrentPage: 1, PerPage: 20},
		},
		detail: domain.ListingDetail{
			ID:        555,
			Title:     "Golf 7 2.0 TDI",
			Price:     18500,
			Available: true,
			Status:    "active",
			Images:    []string{"https://cdn.olx.ba/555-cover.jpg"},
		},
	}

	ctx := context.Background()
	s := NewServer(gw)
	t1, t2 := mcpsdk.NewInMemoryTransports()
	ss, err := s.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "ui-test", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. Verify _meta.ui.resourceUri on get_listing and search_listings.
	toolsRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	wantToolUI := map[string]string{
		"get_listing":        listingGalleryUIURI,
		"search_listings":    searchGalleryUIURI,
		"get_listings_batch": searchGalleryUIURI,
	}
	for _, tool := range toolsRes.Tools {
		wantURI, ok := wantToolUI[tool.Name]
		if !ok {
			continue
		}
		uiMeta, _ := tool.Meta["ui"].(map[string]any)
		if gotURI, _ := uiMeta["resourceUri"].(string); gotURI != wantURI {
			t.Errorf("tool %s _meta.ui.resourceUri = %q, want %q", tool.Name, gotURI, wantURI)
		}
		if gotOAI, _ := tool.Meta["openai/outputTemplate"].(string); gotOAI != wantURI {
			t.Errorf("tool %s _meta[openai/outputTemplate] = %q, want %q", tool.Name, gotOAI, wantURI)
		}
		delete(wantToolUI, tool.Name)
	}
	if len(wantToolUI) > 0 {
		t.Fatalf("missing expected UI-annotated tools: %+v", wantToolUI)
	}

	// 2. Verify ListResources advertises both MCP App resources with CSP domains.
	resList, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	byURI := map[string]*mcpsdk.Resource{}
	for _, r := range resList.Resources {
		byURI[r.URI] = r
	}
	for _, uri := range []string{listingGalleryUIURI, searchGalleryUIURI} {
		r, ok := byURI[uri]
		if !ok {
			t.Fatalf("missing UI resource %s", uri)
		}
		if r.MIMEType != mcpAppMIMEType {
			t.Errorf("resource %s mimeType = %q, want %q", uri, r.MIMEType, mcpAppMIMEType)
		}
		readRes, err := cs.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
		if err != nil {
			t.Fatalf("ReadResource(%s): %v", uri, err)
		}
		if len(readRes.Contents) != 1 {
			t.Fatalf("ReadResource(%s) expected 1 content, got %d", uri, len(readRes.Contents))
		}
		c := readRes.Contents[0]
		if c.MIMEType != mcpAppMIMEType {
			t.Errorf("ReadResource(%s) mimeType = %q, want %q", uri, c.MIMEType, mcpAppMIMEType)
		}
		if !strings.Contains(c.Text, "ui/initialize") || !strings.Contains(c.Text, "ui/notifications/tool-result") {
			t.Errorf("ReadResource(%s) HTML missing MCP Apps handshake/handlers", uri)
		}
		uiMeta, _ := c.Meta["ui"].(map[string]any)
		csp, _ := uiMeta["csp"].(map[string]any)
		domains, _ := csp["resourceDomains"].([]any)
		if len(domains) == 0 {
			t.Errorf("ReadResource(%s) missing _meta.ui.csp.resourceDomains", uri)
		}
	}

	// 3. Verify compact search_listings omits images from JSON while passing
	// cover URLs via CallToolResult._meta.pik_thumbnails for the UI widget.
	searchRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "search_listings",
		Arguments: map[string]any{"keyword": "golf"},
	})
	if err != nil {
		t.Fatalf("CallTool search_listings: %v", err)
	}
	if searchRes.IsError {
		t.Fatalf("search_listings error: %+v", searchRes.Content)
	}
	var rawDoc struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(assertToolText(t, searchRes)), &rawDoc); err != nil {
		t.Fatalf("unmarshal search output: %v", err)
	}
	if len(rawDoc.Items) != 1 {
		t.Fatalf("expected 1 search item, got %d", len(rawDoc.Items))
	}
	if _, hasImages := rawDoc.Items[0]["images"]; hasImages {
		t.Errorf("compact search_listings should still omit images from LLM JSON")
	}
	if gotMain, _ := rawDoc.Items[0]["main_image_url"].(string); gotMain != "https://cdn.olx.ba/555-cover.jpg" {
		t.Errorf("compact search_listings main_image_url = %q, want cover URL", gotMain)
	}
	thumbs, _ := searchRes.Meta["pik_thumbnails"].(map[string]any)
	if got, _ := thumbs["555"].(string); got != "https://cdn.olx.ba/555-cover.jpg" {
		t.Errorf("_meta.pik_thumbnails[555] = %q, want cover URL", got)
	}
}

// TestSearchGalleryStaysCompact guards the layout that keeps a long result
// list short inside a chat: compact thumbnail rows instead of full-width
// photo cards, only the first rows shown until the user asks for more, and
// a height-bounded list that scrolls inside the card.
func TestSearchGalleryStaysCompact(t *testing.T) {
	html := searchGalleryHTML
	for _, want := range []string{
		`var INITIAL_VISIBLE = 6;`,      // first page of rows
		`el("div", "list list-scroll")`, // bounded list container
		`.list-scroll {`,                // its scroll rule
		`max-height: 460px;`,            // height cap
		`overflow-y: auto;`,             // scrolls inside the card
		`flex: 0 0 56px;`,               // small fixed thumbnail
		`el("button", "more"`,           // show more / show less toggle
		`"Prikaži još "`,                // Bosnian label for bs/hr/sr hosts
		`"Show " + n + " more"`,         // English fallback
		`aria-expanded`,                 // toggle state for screen readers
		`state.expanded = false;`,       // new results start collapsed
		`minmax(min(300px, 100%), 1fr)`, // one column on narrow phones
		`prefers-color-scheme: dark`,    // dark theme kept
		`ui/notifications/size-changed`, // host still told the new height
	} {
		if !strings.Contains(html, want) {
			t.Errorf("search gallery HTML missing %q", want)
		}
	}
	for _, gone := range []string{
		`aspect-ratio: 4 / 3;`, // full-width photo cards
		`minmax(210px, 1fr)`,   // old card grid
	} {
		if strings.Contains(html, gone) {
			t.Errorf("search gallery HTML still contains %q", gone)
		}
	}
}
