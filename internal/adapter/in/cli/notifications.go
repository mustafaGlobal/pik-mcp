package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// NotificationsCmd groups OLX.ba account notification subcommands (`pik notifications list|delete|clear-read`).
type NotificationsCmd struct {
	List      NotificationsListCmd      `cmd:"" aliases:"ls" default:"withargs" help:"List your OLX.ba account notifications (obavještenja)."`
	Delete    NotificationsDeleteCmd    `cmd:"" aliases:"rm,remove" help:"Delete one notification by ID."`
	ClearRead NotificationsClearReadCmd `cmd:"" help:"Permanently delete all read notifications (Obriši pročitane)."`
}

// NotificationsListCmd lists one page of account notifications.
type NotificationsListCmd struct {
	HTTPFlags `embed:""`
	Cursor    string `name:"cursor" help:"Page cursor: the next_cursor of a previous page. Omit for the newest notifications."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
	JSONL     bool   `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one notification per line)."`
}

func notificationsGateway(gateway port.PikGateway) (port.PikNotificationsGateway, error) {
	ng, ok := port.AsNotificationsGateway(gateway)
	if !ok {
		return nil, fmt.Errorf("gateway does not support notifications")
	}
	return ng, nil
}

func (c *NotificationsListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	ng, err := notificationsGateway(gateway)
	if err != nil {
		return err
	}
	page, err := ng.ListNotifications(ctx, c.Cursor)
	if err != nil {
		return err
	}
	if page.Notifications == nil {
		page.Notifications = []domain.Notification{}
	}
	if c.JSONL {
		return writeJSONLines(out, page.Notifications)
	}
	if c.JSON {
		return writeJSONLine(out, page)
	}
	renderNotificationsPage(out, page)
	return nil
}

func renderNotificationsPage(out io.Writer, page domain.NotificationsPage) {
	if len(page.Notifications) == 0 {
		fmt.Fprintln(out, "No notifications.")
		printNotificationsCursorHint(out, page.NextCursor)
		return
	}
	if page.Unread != nil {
		fmt.Fprintf(out, "Notifications (%d unread):\n", *page.Unread)
	} else {
		fmt.Fprintln(out, "Notifications:")
	}
	for _, n := range page.Notifications {
		mark := "●"
		if n.Read {
			mark = "○"
		}
		when := n.CreatedAt
		if t, err := time.Parse(time.RFC3339, n.CreatedAt); err == nil {
			when = t.Local().Format("2006-01-02 15:04")
		}
		line := fmt.Sprintf("%s %s [%s] %s", mark, when, n.Category, n.Title)
		if n.Message != "" {
			line += " — " + n.Message
		}
		if n.URL != "" {
			line += "  " + n.URL
		}
		fmt.Fprintln(out, line)
		fmt.Fprintf(out, "  id: %s\n", n.ID)
	}
	printNotificationsCursorHint(out, page.NextCursor)
}

func printNotificationsCursorHint(out io.Writer, next string) {
	if next != "" {
		fmt.Fprintf(out, "More: pik notifications list --cursor %s\n", next)
	}
}

// NotificationsDeleteCmd deletes one notification.
type NotificationsDeleteCmd struct {
	HTTPFlags `embed:""`
	ID        string `arg:"" name:"id" help:"Notification ID (UUID) from 'pik notifications list'."`
	Yes       bool   `name:"yes" short:"y" help:"Skip the confirmation prompt."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
}

func (c *NotificationsDeleteCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	ng, err := notificationsGateway(gateway)
	if err != nil {
		return err
	}
	id, err := domain.ValidateNotificationID(c.ID)
	if err != nil {
		return err
	}
	if err := confirmAction(c.Yes, fmt.Sprintf("Permanently delete notification %s?", id)); err != nil {
		return err
	}
	res, err := ng.DeleteNotification(ctx, id)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if res.Deleted == nil {
		fmt.Fprintf(out, "Delete request accepted for notification %s (the API did not report a count)%s\n", id, unreadLeftSuffix(res.Unread))
		return nil
	}
	fmt.Fprintf(out, "Deleted notification %s%s\n", id, unreadLeftSuffix(res.Unread))
	return nil
}

// NotificationsClearReadCmd deletes every read notification.
type NotificationsClearReadCmd struct {
	HTTPFlags `embed:""`
	Yes       bool `name:"yes" short:"y" help:"Skip the confirmation prompt."`
	JSON      bool `name:"json" help:"Emit JSON output."`
}

func (c *NotificationsClearReadCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	ng, err := notificationsGateway(gateway)
	if err != nil {
		return err
	}
	if err := confirmAction(c.Yes, "Permanently delete all read notifications? Unread ones are kept."); err != nil {
		return err
	}
	res, err := ng.ClearReadNotifications(ctx)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if res.Deleted != nil {
		fmt.Fprintf(out, "Cleared %d read notifications%s\n", *res.Deleted, unreadLeftSuffix(res.Unread))
	} else {
		fmt.Fprintf(out, "Cleared read notifications%s\n", unreadLeftSuffix(res.Unread))
	}
	return nil
}

func unreadLeftSuffix(unread *int) string {
	if unread == nil {
		return ""
	}
	return fmt.Sprintf(" (%d unread left)", *unread)
}
