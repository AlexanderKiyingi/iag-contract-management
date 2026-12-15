package consumer

import (
	"context"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

type fakeSuppliers struct{ got []models.SupplierParty }

func (f *fakeSuppliers) UpsertSupplierParty(_ context.Context, p models.SupplierParty) error {
	f.got = append(f.got, p)
	return nil
}

func TestVendorUpsertedMirrorsSupplier(t *testing.T) {
	sup := &fakeSuppliers{}
	h := &Handler{Store: &fakeStore{}, Suppliers: sup}
	err := h.Handle(context.Background(), platformevents.Envelope{
		ID: "e1", Type: TypeVendorUpserted, Source: "iag.procurement",
		Data: map[string]any{"party_id": "6f1c1b7e-0000-4000-8000-000000000001", "code": "V-1", "name": "Builder Ltd", "currency": "UGX", "status": "Active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sup.got) != 1 || sup.got[0].Name != "Builder Ltd" || sup.got[0].Source != "iag.procurement" || sup.got[0].Code != "V-1" {
		t.Fatalf("mirrored = %+v", sup.got)
	}
	// No party id: nothing to link to.
	if err := h.Handle(context.Background(), platformevents.Envelope{Type: TypeVendorUpserted, Data: map[string]any{"name": "x"}}); err != nil || len(sup.got) != 1 {
		t.Fatalf("party-less event: err=%v mirrored=%d", err, len(sup.got))
	}
	// Without a supplier store the event is ignored.
	if err := (&Handler{Store: &fakeStore{}}).Handle(context.Background(), platformevents.Envelope{Type: TypeVendorUpserted, Data: map[string]any{"party_id": "p"}}); err != nil {
		t.Fatal(err)
	}
}
