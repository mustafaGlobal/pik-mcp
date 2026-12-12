package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
	"github.com/mustafaGlobal/pik-mcp/internal/core/service"
)

// TrackCmd tracks a shipment by OLX.ba order ID or BH Post Express number.
type TrackCmd struct {
	HTTPFlags `embed:""`
	Target    string `arg:"" name:"order-id|tracking-number" help:"OLX.ba order ID or UPU S10 tracking number (e.g. EE123456785BA)."`
	JSON      bool   `name:"json" help:"Emit JSON output."`
}

func (c *TrackCmd) Run(ctx context.Context, gateway port.PikGateway, out io.Writer) error {
	port.Configure(gateway, c.HTTPFlags.options())
	res, err := service.TrackShipment(ctx, gateway, c.Target)
	if err != nil {
		return err
	}
	if c.JSON {
		return writeJSONLine(out, res)
	}
	writeShipmentTracking(out, res)
	return nil
}

func writeShipmentTracking(out io.Writer, res domain.ShipmentTracking) {
	if res.Warning != "" {
		fmt.Fprintln(out, "Note: "+res.Warning)
	}
	head := "Shipment"
	if res.TrackingNumber != "" {
		head += " " + res.TrackingNumber
	}
	if res.Carrier != "" {
		head += " (" + res.Carrier + ")"
	}
	if res.OrderID != nil {
		head += fmt.Sprintf(", order %d", *res.OrderID)
	}
	fmt.Fprintln(out, head)
	status := res.CurrentStatus
	if status == "" {
		status = "unknown"
	}
	line := "Status: " + status
	if res.Delivered != nil && *res.Delivered {
		line += " (delivered)"
	}
	if res.LastUpdated != nil {
		line += ", updated " + *res.LastUpdated
	}
	fmt.Fprintf(out, "%s [source: %s]\n", line, res.Source)
	for _, l := range res.Listings {
		fmt.Fprintf(out, "Item: %s (%d)\n", l.Title, l.ID)
	}
	for _, e := range res.Events {
		when := e.RawTime
		if e.Time != nil {
			when = *e.Time
		}
		parts := []string{}
		if when != "" {
			parts = append(parts, when)
		}
		if e.Location != "" {
			parts = append(parts, e.Location)
		}
		parts = append(parts, e.Status)
		if e.Note != "" {
			parts = append(parts, e.Note)
		}
		fmt.Fprintln(out, "- "+strings.Join(parts, " | "))
	}
	if res.TrackingURL != "" {
		fmt.Fprintln(out, "Courier link: "+res.TrackingURL)
	}
}
