package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// OrdersCmd groups OLX Delivery (Brza dostava) order subcommands (`pik orders list|show|track|accept|cancel`).
type OrdersCmd struct {
	List   OrdersListCmd   `cmd:"" aliases:"ls" default:"withargs" help:"List OLX Delivery orders, filtered by role, state, courier, payment, or a search query."`
	Show   OrdersShowCmd   `cmd:"" aliases:"get" help:"Show full detail and tracking history of an OLX Delivery order."`
	Track  OrdersTrackCmd  `cmd:"" aliases:"pracenje" help:"Follow an order's shipment: stage, courier, tracking number and status milestones."`
	Accept OrdersAcceptCmd `cmd:"" aliases:"confirm" help:"Accept/confirm an incoming OLX Delivery order (requires --yes)."`
	Cancel OrdersCancelCmd `cmd:"" help:"Cancel an OLX Delivery order (requires --yes)."`
}

// OrdersListCmd lists OLX Delivery orders.
type OrdersListCmd struct {
	HTTPFlags `embed:""`
	Role      string `name:"role" default:"all" enum:"all,buying,selling,outgoing,incoming" help:"Filter by role: all, buying (outgoing), or selling (incoming)."`
	State     string `name:"state" default:"all" help:"Filter by state: all, active (aktivne), or finished (zavrsene)."`
	Courier   string `name:"courier" default:"all" help:"Filter by courier: all, bhp (BH Post Express), a2b, or flex (Moja dostava)."`
	Payment   string `name:"payment" default:"all" help:"Filter by payment: all, card, or cod (cash on delivery)."`
	Query     string `name:"query" short:"q" help:"Search order ID, code, tracking number, listing titles, buyer and seller (max 100 characters)."`
	Page      int    `name:"page" default:"1" help:"Result page (1-based)."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
	JSONL     bool   `name:"jsonl" aliases:"ndjson" help:"Emit JSON Lines (one order per line)."`
}

func (c *OrdersListCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support delivery orders")
	}
	res, err := og.ListOrders(ctx, domain.OrderListQuery{
		Role: c.Role, State: c.State, Courier: c.Courier, Payment: c.Payment, Query: c.Query, Page: c.Page,
	})
	if err != nil {
		return err
	}
	if c.JSONL {
		if res.Truncated {
			fmt.Fprintln(ordersStderr, truncatedOrdersNote(res))
		}
		for _, o := range res.Orders {
			if err := writeJSONLine(out, o); err != nil {
				return err
			}
		}
		return nil
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	if res.Truncated {
		fmt.Fprintln(out, truncatedOrdersNote(res))
	}
	if len(res.Orders) == 0 {
		if res.Total > 0 && res.Page > res.LastPage {
			fmt.Fprintf(out, "Page %d is past the last page (%d) of %d matching orders.\n", res.Page, res.LastPage, res.Total)
			return nil
		}
		if res.Filters != nil {
			fmt.Fprintln(out, "No OLX Delivery orders match these filters.")
			return nil
		}
		fmt.Fprintln(out, "No OLX Delivery orders found.")
		return nil
	}
	fmt.Fprintf(out, "OLX Delivery orders (page %d/%d, total %d):\n", res.Page, res.LastPage, res.Total)
	for _, o := range res.Orders {
		title := "(no listing)"
		if len(o.Listings) > 0 && o.Listings[0].Title != "" {
			title = o.Listings[0].Title
		}
		carrier := ""
		if o.Carrier != nil && o.Carrier.Title != "" {
			carrier = " · " + o.Carrier.Title
		}
		fmt.Fprintf(out, "#%d (%s)  [%s]  %.2f KM%s  %s -> %s  (%s)\n",
			o.ID, o.CustomCode, o.Status.Title, o.TotalPrice, carrier, o.Seller.Username, o.Buyer.Username, formatUnixShort(o.CreatedAt))
		fmt.Fprintf(out, "    %s\n", title)
	}
	return nil
}

// ordersStderr receives notes that must not mix with JSON Lines output.
var ordersStderr io.Writer = os.Stderr

func truncatedOrdersNote(res domain.OrdersPage) string {
	return fmt.Sprintf("Note: searched the first %d orders only; total and page count may be higher.", res.Scanned)
}

// OrdersShowCmd displays full details and tracking timeline for one order.
type OrdersShowCmd struct {
	HTTPFlags `embed:""`
	OrderID   int  `arg:"" name:"order-id" help:"OLX Delivery order ID."`
	JSON      bool `name:"json" help:"Emit JSON output."`
}

func (c *OrdersShowCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support delivery orders")
	}
	o, err := og.GetOrder(ctx, c.OrderID)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, o)
	}
	fmt.Fprintf(out, "Order #%d (%s)\n", o.ID, o.CustomCode)
	fmt.Fprintf(out, "Status:      %s", o.Status.Title)
	if o.Status.Description != "" {
		fmt.Fprintf(out, " — %s", o.Status.Description)
	}
	fmt.Fprintln(out)
	if o.Carrier != nil {
		fmt.Fprintf(out, "Carrier:     %s\n", o.Carrier.Title)
	}
	if o.TrackingNumber != "" {
		fmt.Fprintf(out, "Tracking:    %s\n", o.TrackingNumber)
	}
	if o.ExternalIDText != "" {
		fmt.Fprintf(out, "Reference:   %s\n", o.ExternalIDText)
	}
	fmt.Fprintf(out, "Seller:      @%s", o.Seller.Username)
	if o.Seller.City != "" {
		fmt.Fprintf(out, " (%s)", o.Seller.City)
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Buyer:       @%s", o.Buyer.Username)
	if o.Buyer.City != "" {
		fmt.Fprintf(out, " (%s)", o.Buyer.City)
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Total:       %.2f KM (item %.2f KM + delivery %.2f KM)\n", o.TotalPrice, o.Price, o.DeliveryPrice)
	for _, l := range o.Listings {
		fmt.Fprintf(out, "Listing:     #%d %s (%s)\n", l.ID, l.Title, l.URL)
	}
	if len(o.StatusUpdates) > 0 {
		fmt.Fprintln(out, "Timeline:")
		for _, u := range o.StatusUpdates {
			desc := ""
			if strings.TrimSpace(u.Description) != "" {
				desc = " — " + strings.TrimSpace(u.Description)
			}
			fmt.Fprintf(out, "  [%s] %s%s\n", formatUnixShort(u.Timestamp), u.Title, desc)
		}
	}
	return nil
}

// OrdersTrackCmd shows the shipment view (`Prati pošiljku`) of one order.
type OrdersTrackCmd struct {
	HTTPFlags `embed:""`
	OrderID   int  `arg:"" name:"order-id" help:"OLX Delivery order ID."`
	JSON      bool `name:"json" help:"Emit JSON output."`
}

var orderStageLabels = map[string]string{
	"new":        "Waiting for seller approval",
	"preparing":  "Preparing shipment",
	"in_transit": "In transit",
	"delivered":  "Delivered",
	"returned":   "Returned to sender",
	"cancelled":  "Cancelled",
}

func (c *OrdersTrackCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support delivery orders")
	}
	tr, err := og.TrackOrder(ctx, c.OrderID)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, tr)
	}
	stage := orderStageLabels[tr.Stage]
	if stage == "" {
		stage = tr.Status.Title
	}
	fmt.Fprintf(out, "Order #%d (%s): %s\n", tr.OrderID, tr.CustomCode, stage)
	if tr.Carrier != nil && tr.Carrier.Title != "" {
		fmt.Fprintf(out, "Carrier:     %s\n", tr.Carrier.Title)
	}
	if tr.TrackingNumber != "" {
		fmt.Fprintf(out, "Tracking:    %s\n", tr.TrackingNumber)
	} else {
		fmt.Fprintln(out, "Tracking:    not assigned yet")
	}
	if tr.Announcement != "" {
		fmt.Fprintf(out, "Announcement: %s\n", tr.Announcement)
	}
	if tr.TrackingURL != "" {
		fmt.Fprintf(out, "Courier link: %s\n", tr.TrackingURL)
	}
	if tr.IsDelayed || tr.IsDeliveryLate {
		fmt.Fprintln(out, "Note:        this delivery is running late.")
	}
	if len(tr.Milestones) > 0 {
		fmt.Fprintln(out, "Milestones:")
		for _, m := range tr.Milestones {
			marker := " "
			if m.Current {
				marker = ">"
			}
			desc := ""
			if m.Description != "" {
				desc = " — " + m.Description
			}
			fmt.Fprintf(out, "  %s [%s] %s%s\n", marker, formatUnixShort(m.Timestamp), m.Title, desc)
		}
	}
	return nil
}

// OrdersAcceptCmd accepts/confirms an incoming OLX Delivery order.
type OrdersAcceptCmd struct {
	HTTPFlags `embed:""`
	OrderID   int  `arg:"" name:"order-id" help:"Incoming OLX Delivery order ID to accept."`
	Yes       bool `name:"yes" short:"y" help:"Confirm accepting this order."`
	JSON      bool `name:"json" help:"Emit JSON output."`
}

func (c *OrdersAcceptCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if !c.Yes {
		return fmt.Errorf("refusing to accept order #%d without --yes confirmation", c.OrderID)
	}
	port.Configure(gateway, c.HTTPFlags.options())
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support delivery orders")
	}
	res, err := og.ConfirmOrder(ctx, c.OrderID)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	fmt.Fprintf(out, "Accepted order #%d (%s)\n", res.OrderID, res.Message)
	return nil
}

// OrdersCancelCmd cancels an OLX Delivery order.
type OrdersCancelCmd struct {
	HTTPFlags `embed:""`
	OrderID   int    `arg:"" name:"order-id" help:"OLX Delivery order ID to cancel."`
	Reason    string `name:"reason" help:"Optional cancellation reason."`
	Yes       bool   `name:"yes" short:"y" help:"Confirm cancelling this order."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
}

func (c *OrdersCancelCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	if !c.Yes {
		return fmt.Errorf("refusing to cancel order #%d without --yes confirmation", c.OrderID)
	}
	port.Configure(gateway, c.HTTPFlags.options())
	og, ok := port.AsOrdersGateway(gateway)
	if !ok {
		return fmt.Errorf("gateway does not support delivery orders")
	}
	res, err := og.CancelOrder(ctx, c.OrderID, c.Reason)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	fmt.Fprintf(out, "Cancelled order #%d (%s)\n", res.OrderID, res.Message)
	return nil
}
