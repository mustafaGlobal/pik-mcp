package mcp

import (
	"context"
	"fmt"
	"strconv"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type conversationSaveArgs struct {
	ConversationID int `json:"conversation_id" jsonschema:"conversation ID from list_conversations"`
}

func registerConversationSaveWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	add := func(name, title, desc string, saved bool) {
		mcpsdk.AddTool(server, &mcpsdk.Tool{
			Name:        name,
			Title:       title,
			Description: desc,
			Annotations: writeIdempotentAnnotations(title),
		}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in conversationSaveArgs) (*mcpsdk.CallToolResult, domain.ConversationSaveResult, error) {
			sg, ok := port.AsConversationSaveGateway(gateway)
			if !ok {
				return nil, domain.ConversationSaveResult{}, fmt.Errorf("gateway does not support saving conversations")
			}
			return runWriteTool(ctx, gateway, req, name, 0, func(meta *writeAuditMeta) error {
				if in.ConversationID <= 0 {
					return fmt.Errorf("conversation_id must be positive")
				}
				meta.target = "conversation:" + strconv.Itoa(in.ConversationID)
				return nil
			}, func(c context.Context, _ *writeAuditMeta) (domain.ConversationSaveResult, error) {
				return sg.SetConversationSaved(c, in.ConversationID, saved)
			})
		})
	}
	add("save_conversation", "Save a PIK conversation",
		"Save a direct message conversation to your saved folder ('Spasi razgovor'). Idempotent: an already saved conversation is left alone. "+
			"Costs 2-3 requests (state read, save, read-back); saved in the result is the state read back. Requires --enable-writes and OAuth write scope.", true)
	add("unsave_conversation", "Unsave a PIK conversation",
		"Remove a direct message conversation from your saved folder. It does not delete the conversation or its messages. Idempotent. "+
			"Costs 2-3 requests (state read, save toggle, read-back). Requires --enable-writes and OAuth write scope.", false)
}
