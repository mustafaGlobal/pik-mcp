package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

type listOffersArgs struct {
	ConversationID int `json:"conversation_id" jsonschema:"conversation ID from list_conversations; OLX.ba attaches price offers to a buyer-seller conversation"`
}

type sendOfferArgs struct {
	ConversationID int     `json:"conversation_id" jsonschema:"existing conversation ID with the listing's seller (from list_conversations)"`
	Price          float64 `json:"price" jsonschema:"offered price in KM; must be positive"`
	Confirm        bool    `json:"confirm,omitempty" jsonschema:"must be true: a sent offer is binding and visible to the seller"`
}

type decideOfferArgs struct {
	ConversationID int  `json:"conversation_id" jsonschema:"conversation ID holding the pending offer (from list_conversations)"`
	Confirm        bool `json:"confirm,omitempty" jsonschema:"must be true: the decision is sent to the other party and cannot be undone"`
}

func offersGatewayFor(gateway port.PikGateway) (port.PikOffersGateway, error) {
	og, ok := port.AsOffersGateway(gateway)
	if !ok {
		return nil, fmt.Errorf("gateway does not support price offers")
	}
	return og, nil
}

func conversationTarget(id int) string { return fmt.Sprintf("conversation:%d", id) }

func registerOffersReadTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "list_offers",
		Title:       "List price offers (Ponude) in a conversation",
		Description: "List the OLX.ba price offers (Ponude) attached to one buyer-seller conversation: offered price (KM, null when unknown), status (pending/accepted/declined/expired/cancelled, or unknown with the raw OLX label in raw_status), sender, listing and asking price. Requires login. One authenticated GET; offers is [] when the conversation has none. Find conversation IDs with list_conversations.",
		Annotations: readOnlyAnnotations("List price offers in a conversation"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in listOffersArgs) (*mcpsdk.CallToolResult, domain.ConversationOffers, error) {
		og, err := offersGatewayFor(gateway)
		if err != nil {
			return nil, domain.ConversationOffers{}, err
		}
		if in.ConversationID <= 0 {
			return nil, domain.ConversationOffers{}, fmt.Errorf("conversation_id must be positive")
		}
		return runWithAuth(ctx, gateway, req, func(c context.Context) (domain.ConversationOffers, error) {
			return og.ListOffers(c, in.ConversationID)
		})
	})
}

func registerOffersWriteTools(server *mcpsdk.Server, gateway port.PikGateway) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        "send_offer",
		Title:       "Send a price offer (Ponuda) in a conversation",
		Description: "Send a binding OLX.ba price offer (Ponuda) in KM inside an existing conversation with the seller. The seller sees it immediately and may accept it; it cannot be recalled from here. Price must be positive. If the seller disabled offers, the OLX error is returned unchanged. Requires --enable-writes, OAuth write scope, and confirm=true; audited to audit.jsonl.",
		Annotations: writeOnceAnnotations("Send a price offer in a conversation"),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in sendOfferArgs) (*mcpsdk.CallToolResult, domain.OfferMutationResult, error) {
		og, err := offersGatewayFor(gateway)
		if err != nil {
			return nil, domain.OfferMutationResult{}, err
		}
		input := domain.CreateOfferInput{ConversationID: in.ConversationID, Price: in.Price}
		return runWriteTool(ctx, gateway, req, "send_offer", 0, func(meta *writeAuditMeta) error {
			meta.target = conversationTarget(in.ConversationID)
			if err := input.Validate(); err != nil {
				return err
			}
			if !in.Confirm {
				meta.outcome = "denied_confirm"
				return fmt.Errorf("send_offer requires confirm=true to send a binding %.2f KM offer in conversation #%d", in.Price, in.ConversationID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.OfferMutationResult, error) {
			return og.SendOffer(c, input)
		})
	})

	registerOfferDecisionTool(server, gateway, "accept_offer", domain.OfferDecisionAccept,
		"Accept the pending price offer in a conversation",
		"Accept the pending OLX.ba price offer (Ponuda) of a conversation. Accepting is binding: the other party is notified and the agreed price applies. Run list_offers first to check the price. Requires --enable-writes, OAuth write scope, and confirm=true; audited to audit.jsonl.",
		writeOnceAnnotations("Accept the pending price offer in a conversation"))
	registerOfferDecisionTool(server, gateway, "decline_offer", domain.OfferDecisionDecline,
		"Decline the pending price offer in a conversation",
		"Decline the pending OLX.ba price offer (Ponuda) of a conversation. The other party is notified and the offer cannot be re-opened from here. Run list_offers first. Requires --enable-writes, OAuth write scope, and confirm=true; audited to audit.jsonl.",
		destructiveAnnotations("Decline the pending price offer in a conversation"))
}

func registerOfferDecisionTool(server *mcpsdk.Server, gateway port.PikGateway, name, decision, title, description string, annotations *mcpsdk.ToolAnnotations) {
	mcpsdk.AddTool(server, &mcpsdk.Tool{
		Name:        name,
		Title:       title,
		Description: description,
		Annotations: annotations,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in decideOfferArgs) (*mcpsdk.CallToolResult, domain.OfferMutationResult, error) {
		og, err := offersGatewayFor(gateway)
		if err != nil {
			return nil, domain.OfferMutationResult{}, err
		}
		return runWriteTool(ctx, gateway, req, name, 0, func(meta *writeAuditMeta) error {
			meta.target = conversationTarget(in.ConversationID)
			if in.ConversationID <= 0 {
				return fmt.Errorf("conversation_id must be positive")
			}
			if !in.Confirm {
				meta.outcome = "denied_confirm"
				return fmt.Errorf("%s requires confirm=true to %s the offer in conversation #%d", name, decision, in.ConversationID)
			}
			return nil
		}, func(c context.Context, _ *writeAuditMeta) (domain.OfferMutationResult, error) {
			if decision == domain.OfferDecisionAccept {
				return og.AcceptOffer(c, in.ConversationID)
			}
			return og.DeclineOffer(c, in.ConversationID)
		})
	})
}
