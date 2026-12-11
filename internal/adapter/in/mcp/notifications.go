package mcp

import (
	"context"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type listNotificationsArgs struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor from a previous list_notifications result; omit for the newest page"`
}

type deleteNotificationArgs struct {
	ID      string `json:"id" jsonschema:"notification UUID from list_notifications"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"must be true to confirm permanently deleting this notification"`
}

type clearReadNotificationsArgs struct {
	Confirm bool `json:"confirm,omitempty" jsonschema:"must be true to confirm permanently deleting all read notifications (unread ones are kept)"`
}

func registerNotificationsReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:  "list_notifications",
		Title: "List OLX.ba account notifications",
		Description: "List the authenticated user's OLX.ba account notifications (obavještenja), newest first, 20 per page. " +
			"Each item has id (UUID), category (raw event), title, message, action, absolute http(s) url, external=true when the url leaves olx.ba/pik.ba, listing_id for listing links, read, and created_at (UTC). " +
			"Returns unread (total unread count) and next_cursor; pass next_cursor as cursor for the next page. Listing does not mark notifications read.",
		Annotations: readOnlyAnnotations("List OLX.ba account notifications"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listNotificationsArgs) (*mcpsdk.CallToolResult, domain.NotificationsPage, error) {
		ng, ok := port.AsNotificationsGateway(gateway)
		if !ok {
			return nil, domain.NotificationsPage{}, fmt.Errorf("gateway does not support notifications")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.NotificationsPage, error) {
			page, err := ng.ListNotifications(c, in.Cursor)
			if err == nil && page.Notifications == nil {
				page.Notifications = []domain.Notification{}
			}
			return page, err
		})
	})
}

func registerNotificationsWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "delete_notification",
		Title:       "Delete an OLX.ba notification",
		Description: "Permanently delete one OLX.ba account notification by its UUID from list_notifications. Requires confirm=true. Requires --enable-writes and OAuth write scope.",
		Annotations: destructiveAnnotations("Delete an OLX.ba notification"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in deleteNotificationArgs) (*mcpsdk.CallToolResult, domain.NotificationMutationResult, error) {
		ng, ok := port.AsNotificationsGateway(gateway)
		if !ok {
			return nil, domain.NotificationMutationResult{}, fmt.Errorf("gateway does not support notifications")
		}
		var id string
		return runWriteTool(ctx, gateway, req, "delete_notification", 0, func(meta *writeAuditMeta) error {
			meta.target = strings.TrimSpace(in.ID)
			validID, err := domain.ValidateNotificationID(in.ID)
			if err != nil {
				return err
			}
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return fmt.Errorf("delete_notification permanently removes notification %s; re-call with confirm=true", validID)
			}
			id = validID
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (domain.NotificationMutationResult, error) {
			res, err := ng.DeleteNotification(c, id)
			meta.count = res.Deleted
			return res, err
		})
	})

	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "clear_read_notifications",
		Title:       "Clear read OLX.ba notifications",
		Description: "Permanently delete every read OLX.ba account notification (Obriši pročitane); unread ones are kept. Requires confirm=true. Requires --enable-writes and OAuth write scope.",
		Annotations: destructiveAnnotations("Clear read OLX.ba notifications"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in clearReadNotificationsArgs) (*mcpsdk.CallToolResult, domain.NotificationMutationResult, error) {
		ng, ok := port.AsNotificationsGateway(gateway)
		if !ok {
			return nil, domain.NotificationMutationResult{}, fmt.Errorf("gateway does not support notifications")
		}
		return runWriteTool(ctx, gateway, req, "clear_read_notifications", 0, func(meta *writeAuditMeta) error {
			if !in.Confirm {
				meta.outcome = "confirm_required"
				return fmt.Errorf("clear_read_notifications permanently deletes all read notifications (unread are kept); re-call with confirm=true")
			}
			return nil
		}, func(c context.Context, meta *writeAuditMeta) (domain.NotificationMutationResult, error) {
			res, err := ng.ClearReadNotifications(c)
			meta.count = res.Deleted
			return res, err
		})
	})
}
