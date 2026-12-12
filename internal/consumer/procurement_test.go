package consumer

import (
	"context"
	"errors"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

type fakeStore struct {
	got []persistence.ProcurementOutcome
	err error
}

func (f *fakeStore) SetRequisitionProcurementOutcome(_ context.Context, o persistence.ProcurementOutcome) (*models.GovRequisition, error) {
	f.got = append(f.got, o)
	if f.err != nil {
		return nil, f.err
	}
	return &models.GovRequisition{No: o.Ref, Requester: "pm@iag.test", ProcurementNote: o.Note}, nil
}

type fakeNotifier struct{ calls []map[string]string }

func (f *fakeNotifier) PublishAlertTo(_ context.Context, _, _, recipient, _ string, vars map[string]string, _ string) {
	v := map[string]string{"recipient": recipient}
	for k, x := range vars {
		v[k] = x
	}
	f.calls = append(f.calls, v)
}

func TestHandleApproved(t *testing.T) {
	st, nt := &fakeStore{}, &fakeNotifier{}
	h := &Handler{Store: st, Notify: nt}
	err := h.Handle(context.Background(), platformevents.Envelope{ID: "e1", Type: TypeGovRequisitionApproved, Data: map[string]any{
		"requisitionRef": "REQ-7", "procurementRequisitionId": "p-1", "procurementDocNo": "PR-2026-0007",
		"approvedBy": "ceo@iag.test", "approvedAt": "2026-12-10T10:00:00Z",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.got) != 1 {
		t.Fatalf("want 1 store call, got %d", len(st.got))
	}
	o := st.got[0]
	if o.Ref != "REQ-7" || o.Status != models.ProcurementApproved || o.ProcurementDocNo != "PR-2026-0007" || o.DecidedBy != "ceo@iag.test" || o.DecidedAt == nil {
		t.Fatalf("unexpected outcome %+v", o)
	}
	if len(nt.calls) != 1 || nt.calls[0]["recipient"] != "pm@iag.test" {
		t.Fatalf("notification %+v", nt.calls)
	}
}

func TestHandleRejectedCarriesReason(t *testing.T) {
	st := &fakeStore{}
	h := &Handler{Store: st}
	if err := h.Handle(context.Background(), platformevents.Envelope{ID: "e2", Type: TypeGovRequisitionRejected, Data: map[string]any{
		"requisitionRef": "REQ-8", "rejectedBy": "gm@iag.test", "reason": "over budget",
	}}); err != nil {
		t.Fatal(err)
	}
	if st.got[0].Status != models.ProcurementRejected || st.got[0].Note != "over budget" || st.got[0].DecidedBy != "gm@iag.test" {
		t.Fatalf("unexpected outcome %+v", st.got[0])
	}
}

func TestHandleIgnoresOtherTypes(t *testing.T) {
	st := &fakeStore{}
	h := &Handler{Store: st}
	for _, typ := range []string{"procurement.requisition.approved", "contracts.requisition.approved", "pm.requisition.submitted"} {
		if err := h.Handle(context.Background(), platformevents.Envelope{ID: "x", Type: typ, Data: map[string]any{"requisitionRef": "R"}}); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
	if len(st.got) != 0 {
		t.Fatalf("other types must not touch the store: %+v", st.got)
	}
}

func TestHandleMissingRefIsPermanent(t *testing.T) {
	h := &Handler{Store: &fakeStore{}}
	err := h.Handle(context.Background(), platformevents.Envelope{ID: "e3", Type: TypeGovRequisitionApproved, Data: map[string]any{}})
	var perm *platformevents.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("want permanent error, got %v", err)
	}
}

func TestHandleUnknownRequisitionIsDropped(t *testing.T) {
	h := &Handler{Store: &fakeStore{err: persistence.ErrGovNotFound}}
	if err := h.Handle(context.Background(), platformevents.Envelope{ID: "e4", Type: TypeGovRequisitionApproved, Data: map[string]any{"requisitionRef": "GONE"}}); err != nil {
		t.Fatalf("unknown requisition should be skipped, got %v", err)
	}
}

func TestHandleStoreErrorIsRetried(t *testing.T) {
	boom := errors.New("db down")
	h := &Handler{Store: &fakeStore{err: boom}}
	err := h.Handle(context.Background(), platformevents.Envelope{ID: "e5", Type: TypeGovRequisitionRejected, Data: map[string]any{"requisitionRef": "R"}})
	var perm *platformevents.PermanentError
	if !errors.Is(err, boom) || errors.As(err, &perm) {
		t.Fatalf("store errors must be transient, got %v", err)
	}
}
