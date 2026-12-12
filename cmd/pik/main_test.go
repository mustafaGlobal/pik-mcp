package main

import (
	"context"
	"errors"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/adapter/out/bhposta"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestGatewayWiring(t *testing.T) {
	t.Setenv(bhposta.EnableEnv, "")
	gw := newGateway()
	if _, ok := port.AsOrdersGateway(gw); !ok {
		t.Fatal("orders gateway lost by the wrapper")
	}
	if _, ok := port.AsAuthGateway(gw); !ok {
		t.Fatal("auth gateway lost by the wrapper")
	}
	ct, ok := port.AsCarrierTracker(gw)
	if !ok {
		t.Fatal("carrier tracker not attached")
	}
	if _, err := ct.TrackShipment(context.Background(), "EE123456785BA"); !errors.Is(err, port.ErrCarrierDisabled) {
		t.Fatalf("carrier should be off by default, got %v", err)
	}
}
