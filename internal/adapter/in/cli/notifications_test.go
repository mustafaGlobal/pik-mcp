package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type notificationsStubGateway struct {
	port.PikGateway
	profile   string
	page      domain.NotificationsPage
	cursor    string
	deletedID string
	cleared   bool
}

func (g *notificationsStubGateway) SetProfile(profile string) error {
	g.profile = profile
	return nil
}

func (g *notificationsStubGateway) Locations(_ context.Context) ([]domain.Country, error) {
	return nil, nil
}

func (g *notificationsStubGateway) ListNotifications(_ context.Context, cursor string) (domain.NotificationsPage, error) {
	g.cursor = cursor
	return g.page, nil
}

func (g *notificationsStubGateway) DeleteNotification(_ context.Context, id string) (domain.NotificationMutationResult, error) {
	g.deletedID = id
	one, two := 1, 2
	return domain.NotificationMutationResult{Action: "deleted", IDs: []string{id}, Deleted: &one, Unread: &two}, nil
}

func (g *notificationsStubGateway) ClearReadNotifications(_ context.Context) (domain.NotificationMutationResult, error) {
	g.cleared = true
	three, two := 3, 2
	return domain.NotificationMutationResult{Action: "cleared_read", Deleted: &three, Unread: &two}, nil
}

var _ port.PikNotificationsGateway = (*notificationsStubGateway)(nil)
var _ port.ProfileConfigurable = (*notificationsStubGateway)(nil)

func TestCLINotificationsCommands(t *testing.T) {
	origTerm := isTermFn
	t.Cleanup(func() { isTermFn = origTerm })

	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	unread := 1
	gw := &notificationsStubGateway{page: domain.NotificationsPage{
		Notifications: []domain.Notification{
			{ID: "9310885c-460b-4126-ae07-5b86d65c0dd9", Category: "new_user", Title: "Dobrodošli na PIK.BA!", Message: "Čestitamo!", URL: "https://olx.ba/vodic", CreatedAt: "2026-12-11T11:50:45Z"},
			{ID: id, Category: "listing_question", Title: "Novo pitanje", URL: "https://olx.ba/artikal/79571154", ListingID: 79571154, Read: true, CreatedAt: "2026-12-10T09:00:00Z"},
		},
		Unread:  &unread,
		PerPage: 20,
	}}
	ctx := context.Background()
	var out bytes.Buffer

	// --json
	if code := Run(ctx, []string{"pik", "notifications", "list", "--json"}, gw, &out); code != 0 {
		t.Fatalf("list --json exit=%d out=%s", code, out.String())
	}
	var page domain.NotificationsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Notifications) != 2 {
		t.Fatalf("decode list --json: %v (raw=%s)", err, out.String())
	}

	// --jsonl
	out.Reset()
	if code := Run(ctx, []string{"pik", "notifications", "list", "--jsonl"}, gw, &out); code != 0 {
		t.Fatalf("list --jsonl exit=%d", code)
	}
	var lines []string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("list --jsonl lines=%d out=%s", len(lines), out.String())
	}
	for _, l := range lines {
		if !json.Valid([]byte(l)) {
			t.Fatalf("invalid JSONL line %q", l)
		}
	}

	// Bare `pik notifications` defaults to list, human output.
	out.Reset()
	if code := Run(ctx, []string{"pik", "notifications"}, gw, &out); code != 0 {
		t.Fatalf("notifications exit=%d", code)
	}
	human := out.String()
	for _, want := range []string{"Notifications (1 unread):", "● ", "○ ", "[new_user] Dobrodošli na PIK.BA! — Čestitamo!  https://olx.ba/vodic", "id: " + id} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}
	if strings.Contains(human, "--cursor") {
		t.Fatalf("last page should not print a cursor hint:\n%s", human)
	}

	// --cursor is passed through; a page with NextCursor prints the hint.
	gw.page.NextCursor = "eyJpZCI6MX0"
	out.Reset()
	if code := Run(ctx, []string{"pik", "notifications", "list", "--cursor", "abc"}, gw, &out); code != 0 || gw.cursor != "abc" {
		t.Fatalf("list --cursor exit=%d cursor=%q", code, gw.cursor)
	}
	if !strings.Contains(out.String(), "More: pik notifications list --cursor eyJpZCI6MX0") {
		t.Fatalf("missing cursor hint:\n%s", out.String())
	}

	// delete
	out.Reset()
	if code := Run(ctx, []string{"pik", "notifications", "delete", id, "--yes", "--json"}, gw, &out); code != 0 || gw.deletedID != id {
		t.Fatalf("delete exit=%d deletedID=%q", code, gw.deletedID)
	}
	out.Reset()
	if err := (&NotificationsDeleteCmd{ID: id, Yes: true}).Run(ctx, gw, &out); err != nil || !strings.Contains(out.String(), "Deleted notification "+id+" (2 unread left)") {
		t.Fatalf("delete human err=%v out=%s", err, out.String())
	}

	// Review Focus #1: malformed IDs never reach the gateway.
	gw.deletedID = ""
	if code := Run(ctx, []string{"pik", "notifications", "delete", "12345"}, gw, &out); code != 1 || gw.deletedID != "" {
		t.Fatalf("delete 12345 exit=%d deletedID=%q", code, gw.deletedID)
	}
	if err := (&NotificationsDeleteCmd{ID: "12345"}).Run(ctx, gw, &out); err == nil || !strings.Contains(err.Error(), "must be a UUID") {
		t.Fatalf("delete 12345 err=%v", err)
	}

	// clear-read
	out.Reset()
	if code := Run(ctx, []string{"pik", "notifications", "clear-read", "--yes"}, gw, &out); code != 0 || !gw.cleared {
		t.Fatalf("clear-read exit=%d cleared=%v", code, gw.cleared)
	}
	if !strings.Contains(out.String(), "Cleared 3 read notifications (2 unread left)") {
		t.Fatalf("clear-read output: %s", out.String())
	}

	// Without --yes in a non-interactive shell, nothing is deleted.
	gw.cleared = false
	gw.deletedID = ""
	isTermFn = func() bool { return false }
	if err := (&NotificationsDeleteCmd{ID: id}).Run(ctx, gw, &out); err == nil || !strings.Contains(err.Error(), "Re-run with --yes") || gw.deletedID != "" {
		t.Fatalf("delete without --yes err=%v deletedID=%q", err, gw.deletedID)
	}
	if err := (&NotificationsClearReadCmd{}).Run(ctx, gw, &out); err == nil || !strings.Contains(err.Error(), "Re-run with --yes") || gw.cleared {
		t.Fatalf("clear-read without --yes err=%v cleared=%v", err, gw.cleared)
	}

	// Review Focus #4: unknown unread count drops the count from the header.
	gw.page.Unread = nil
	gw.page.NextCursor = ""
	out.Reset()
	if err := (&NotificationsListCmd{}).Run(ctx, gw, &out); err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(out.String(), "\n", 2)[0]; first != "Notifications:" {
		t.Fatalf("header with nil unread = %q", first)
	}

	// Review Focus #2: empty account.
	gw.page = domain.NotificationsPage{}
	out.Reset()
	if err := (&NotificationsListCmd{}).Run(ctx, gw, &out); err != nil || strings.TrimSpace(out.String()) != "No notifications." {
		t.Fatalf("empty list err=%v out=%q", err, out.String())
	}
	// An empty page can still have older pages behind it.
	gw.page.NextCursor = "eyJpZCI6Mn0"
	out.Reset()
	if err := (&NotificationsListCmd{}).Run(ctx, gw, &out); err != nil || !strings.Contains(out.String(), "No notifications.") || !strings.Contains(out.String(), "--cursor eyJpZCI6Mn0") {
		t.Fatalf("empty page with cursor err=%v out=%q", err, out.String())
	}
	gw.page.NextCursor = ""
	out.Reset()
	if err := (&NotificationsListCmd{JSON: true}).Run(ctx, gw, &out); err != nil || !strings.Contains(strings.Join(strings.Fields(out.String()), ""), `"notifications":[]`) {
		t.Fatalf("empty list --json err=%v out=%s", err, out.String())
	}
}
