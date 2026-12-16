package main

import (
	"context"
	"os"
	_ "time/tzdata"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/in/cli"
	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/bhposta"
	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/pik"
	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
)

// gateway attaches the posta.ba carrier tracker to the PIK client. Embedding
// the concrete *pik.Client keeps every optional PIK port detectable.
type gateway struct {
	*pik.Client
	carrier *bhposta.Client
}

func (g gateway) TrackShipment(ctx context.Context, trackingNumber string) (domain.ShipmentTracking, error) {
	return g.carrier.TrackShipment(ctx, trackingNumber)
}

// main is the composition root: wire adapters to the core via ports.
func main() {
	gw := newGateway()

	os.Exit(cli.Run(context.Background(), os.Args, gw, os.Stdout))
}

func newGateway() gateway {
	return gateway{Client: pik.NewClient(), carrier: bhposta.NewFromEnv()}
}
