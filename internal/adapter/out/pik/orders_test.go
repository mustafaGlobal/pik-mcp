package pik

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

func TestDeliveryOrdersReadConfirmCancelAndErrors(t *testing.T) {
	t.Setenv("PIK_CONFIG_DIR", t.TempDir())
	t.Setenv("PIK_TOKEN", "tok-orders")

	var cancelPayload map[string]any
	var authFail atomic.Bool
	var confirmStatus atomic.Int32
	confirmStatus.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authFail.Load() || r.Header.Get("Authorization") != "Bearer tok-orders" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/delivery":
			if r.URL.Query().Get("role") == "selling" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{},
					"meta": map[string]any{"current_page": 1, "last_page": 1, "per_page": 20, "total": 0},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":                      3711066,
						"custom_code":             "OLX3711066",
						"tracking_number":         "BH123456",
						"external_id":             14285790,
						"external_id_text":        "Broj Najave BHP: 14285790",
						"original_price":          450,
						"original_delivery_price": 11,
						"total_price":             "461,00",
						"can_cancel":              true,
						"status":                  map[string]any{"id": 1, "title": "Odobreno", "description": "Narudžba odobrena."},
						"status_updates": []map[string]any{
							{"status": 0, "title": "Čekanje", "timestamp": 1796148845},
							{"status": 1, "title": "Odobreno", "timestamp": 1796148964},
						},
						"delivery_type": map[string]any{"id": 2, "label": "bhp", "title": "BH Post Express"},
						"buyer":         map[string]any{"username": "mustafa1234567", "name": "Mustafa", "city": "Tuzla"},
						"seller":        map[string]any{"id": 73195, "username": "vujs", "location": map[string]any{"name": "Banja Luka"}},
						"listings": []map[string]any{
							{"id": 79571154, "title": "Laptop Lenovo i5", "slug": "laptop-lenovo-79571154", "display_price": "450 KM", "price": 450},
						},
						"created_at": 1796148845,
					},
				},
				"meta": map[string]any{"current_page": 1, "last_page": 1, "per_page": 20, "total": 1},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/delivery/3711066/confirm":
			st := int(confirmStatus.Load())
			w.WriteHeader(st)
			if st == http.StatusOK {
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Narudžba potvrđena"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"status": st, "message": "validation error"}})
		case r.Method == http.MethodPost && r.URL.Path == "/delivery/3711066/cancel":
			_ = json.NewDecoder(r.Body).Decode(&cancelPayload)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Narudžba otkazana"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := newSellerTestClient(srv.URL, t.TempDir(), true)
	ctx := context.Background()

	// ListOrders (buying + selling)
	buying, err := client.ListOrders(ctx, domain.OrderListQuery{Role: "outgoing", Page: 1})
	if err != nil {
		t.Fatalf("ListOrders(outgoing): %v", err)
	}
	if buying.Role != "buying" || len(buying.Orders) != 1 || buying.Orders[0].TotalPrice != 461 || buying.Orders[0].Carrier.Title != "BH Post Express" {
		t.Fatalf("unexpected buying orders: %+v", buying)
	}
	selling, err := client.ListOrders(ctx, domain.OrderListQuery{Role: "incoming", Page: 1})
	if err != nil || selling.Role != "selling" || len(selling.Orders) != 0 {
		t.Fatalf("unexpected selling orders: err=%v res=%+v", err, selling)
	}

	// GetOrder found & not found
	ord, err := client.GetOrder(ctx, 3711066)
	if err != nil || ord.CustomCode != "OLX3711066" || len(ord.StatusUpdates) != 2 || len(ord.Listings) != 1 {
		t.Fatalf("GetOrder(3711066): err=%v ord=%+v", err, ord)
	}
	if _, err := client.GetOrder(ctx, 9999999); !errors.Is(err, port.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing order, got %v", err)
	}

	// ConfirmOrder & CancelOrder
	conf, err := client.ConfirmOrder(ctx, 3711066)
	if err != nil || conf.Action != "confirm" || conf.Message != "Narudžba potvrđena" {
		t.Fatalf("ConfirmOrder: err=%v res=%+v", err, conf)
	}
	canc, err := client.CancelOrder(ctx, 3711066, "Promijenio mišljenje")
	if err != nil || canc.Action != "cancel" || cancelPayload["reason"] != "Promijenio mišljenje" {
		t.Fatalf("CancelOrder: err=%v res=%+v payload=%+v", err, canc, cancelPayload)
	}

	// Validation & 422 & 401
	if _, err := client.ListOrders(ctx, domain.OrderListQuery{Role: "bogus", Page: 1}); err == nil {
		t.Fatal("expected error for invalid role")
	}
	confirmStatus.Store(http.StatusUnprocessableEntity)
	if _, err := client.ConfirmOrder(ctx, 3711066); !errors.Is(err, port.ErrValidation) {
		t.Fatalf("expected ErrValidation on 422, got %v", err)
	}
	authFail.Store(true)
	if _, err := client.ListOrders(ctx, domain.OrderListQuery{Page: 1}); !errors.Is(err, port.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on 401, got %v", err)
	}
}
