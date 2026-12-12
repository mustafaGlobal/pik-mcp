package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// OffersCmd groups price offer ("Ponude") subcommands
// (`pik offers list|send|accept|decline`). OLX.ba scopes offers to a
// buyer-seller conversation, so every subcommand takes a conversation ID
// (see `pik messages list`).
type OffersCmd struct {
	List    OffersListCmd    `cmd:"" aliases:"ls" help:"List the price offers of a conversation."`
	Send    OffersSendCmd    `cmd:"" help:"Send a binding price offer in a conversation (requires --yes)."`
	Accept  OffersAcceptCmd  `cmd:"" help:"Accept the pending price offer of a conversation (requires --yes)."`
	Decline OffersDeclineCmd `cmd:"" aliases:"reject" help:"Decline the pending price offer of a conversation (requires --yes)."`
}

func offersGateway(gateway port.PikGateway) (port.PikOffersGateway, error) {
	og, ok := port.AsOffersGateway(gateway)
	if !ok {
		return nil, fmt.Errorf("gateway does not support price offers")
	}
	return og, nil
}

// OffersListCmd lists the offers of one conversation.
type OffersListCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID (from 'pik messages list')."`
	JSON           bool `name:"json" help:"Emit JSON output."`
	JSONL          bool `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one offer per line)."`
}

func (c *OffersListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if c.ConversationID <= 0 {
		return fmt.Errorf("conversation-id must be positive")
	}
	port.Configure(gateway, c.HTTPFlags.options())
	og, err := offersGateway(gateway)
	if err != nil {
		return err
	}
	res, err := og.ListOffers(ctx, c.ConversationID)
	if err != nil {
		return err
	}
	if c.JSONL {
		return writeJSONLines(out, res.Offers)
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if len(res.Offers) == 0 {
		fmt.Fprintf(out, "No price offers in conversation #%d.\n", res.ConversationID)
		return nil
	}
	fmt.Fprintf(out, "Price offers in conversation #%d:\n", res.ConversationID)
	for _, o := range res.Offers {
		fmt.Fprintln(out, "  "+formatOfferLine(o))
	}
	return nil
}

func formatOfferLine(o domain.PriceOffer) string {
	var b strings.Builder
	if o.ID > 0 {
		fmt.Fprintf(&b, "#%d ", o.ID)
	}
	if o.Price != nil {
		fmt.Fprintf(&b, "%.2f KM", *o.Price)
	} else {
		b.WriteString("? KM")
	}
	status := o.Status
	if o.RawStatus != "" && o.RawStatus != o.Status {
		status += " (" + o.RawStatus + ")"
	}
	fmt.Fprintf(&b, "  [%s]", status)
	if o.SenderUsername != "" {
		fmt.Fprintf(&b, "  from @%s", o.SenderUsername)
	}
	if o.ListingPrice != nil {
		fmt.Fprintf(&b, "  (asking %.2f KM)", *o.ListingPrice)
	}
	if o.CreatedAt != "" {
		fmt.Fprintf(&b, "  %s", o.CreatedAt)
	}
	return b.String()
}

func printOfferMutation(out io.Writer, verb string, res domain.OfferMutationResult) {
	fmt.Fprintf(out, "%s offer in conversation #%d", verb, res.ConversationID)
	if res.Message != "" {
		fmt.Fprintf(out, " (%s)", res.Message)
	}
	fmt.Fprintln(out)
	if res.Offer != nil {
		fmt.Fprintln(out, "  "+formatOfferLine(*res.Offer))
	}
}

// OffersSendCmd sends a price offer.
type OffersSendCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int     `arg:"" name:"conversation-id" help:"Conversation ID with the seller (start one with the listing's seller first)."`
	Price          float64 `name:"price" required:"" help:"Offered price in KM (must be positive)."`
	Yes            bool    `name:"yes" short:"y" help:"Confirm sending this binding offer."`
	JSON           bool    `name:"json" help:"Emit JSON output."`
}

func (c *OffersSendCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	input := domain.CreateOfferInput{ConversationID: c.ConversationID, Price: c.Price}
	if err := input.Validate(); err != nil {
		return err
	}
	if !c.Yes {
		return fmt.Errorf("refusing to send a %.2f KM offer in conversation #%d without --yes confirmation", c.Price, c.ConversationID)
	}
	port.Configure(gateway, c.HTTPFlags.options())
	og, err := offersGateway(gateway)
	if err != nil {
		return err
	}
	res, err := og.SendOffer(ctx, input)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	printOfferMutation(out, "Sent", res)
	return nil
}

// OffersAcceptCmd accepts the pending offer of a conversation.
type OffersAcceptCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID holding the pending offer."`
	Yes            bool `name:"yes" short:"y" help:"Confirm accepting this offer."`
	JSON           bool `name:"json" help:"Emit JSON output."`
}

func (c *OffersAcceptCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	return runOfferDecision(ctx, gateway, out, c.HTTPFlags, c.ConversationID, c.Yes, c.JSON, domain.OfferDecisionAccept)
}

// OffersDeclineCmd declines the pending offer of a conversation.
type OffersDeclineCmd struct {
	HTTPFlags      `embed:""`
	ConversationID int  `arg:"" name:"conversation-id" help:"Conversation ID holding the pending offer."`
	Yes            bool `name:"yes" short:"y" help:"Confirm declining this offer."`
	JSON           bool `name:"json" help:"Emit JSON output."`
}

func (c *OffersDeclineCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	return runOfferDecision(ctx, gateway, out, c.HTTPFlags, c.ConversationID, c.Yes, c.JSON, domain.OfferDecisionDecline)
}

func runOfferDecision(ctx context.Context, gateway port.PikGateway, out io.Writer, flags HTTPFlags, conversationID int, yes, asJSON bool, decision string) error {
	if conversationID <= 0 {
		return fmt.Errorf("conversation-id must be positive")
	}
	if !yes {
		return fmt.Errorf("refusing to %s the offer in conversation #%d without --yes confirmation", decision, conversationID)
	}
	port.Configure(gateway, flags.options())
	og, err := offersGateway(gateway)
	if err != nil {
		return err
	}
	var res domain.OfferMutationResult
	if decision == domain.OfferDecisionAccept {
		res, err = og.AcceptOffer(ctx, conversationID)
	} else {
		res, err = og.DeclineOffer(ctx, conversationID)
	}
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONLine(out, res)
	}
	verb := "Accepted"
	if decision == domain.OfferDecisionDecline {
		verb = "Declined"
	}
	printOfferMutation(out, verb, res)
	return nil
}
