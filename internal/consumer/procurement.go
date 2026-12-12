// Package consumer reads procurement's decisions on governance requisitions
// from iag.commercial.
//
// A contract-management approval hands the requisition to procurement
// (contracts.requisition.approved), which re-approves it against the
// department budget. Procurement answers with
// procurement.governance_requisition.approved / .rejected; this consumer
// records that answer on the requisition and tells the requester.
package consumer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

const (
	TypeGovRequisitionApproved = "procurement.governance_requisition.approved"
	TypeGovRequisitionRejected = "procurement.governance_requisition.rejected"
	// TypeVendorUpserted is the platform supplier master (procurement and
	// finance publish it); mirrored so contractors can be linked to a supplier.
	TypeVendorUpserted = "party.vendor.upserted"

	// GroupID is this service's consumer group on iag.commercial.
	GroupID = "iag.contract-management.commercial"
)

// Store is the persistence the handler needs.
type Store interface {
	SetRequisitionProcurementOutcome(ctx context.Context, o persistence.ProcurementOutcome) (*models.GovRequisition, error)
}

// Notifier tells the requester (or the contracts approvals audience) about the
// decision. *events.Bus satisfies it.
type Notifier interface {
	PublishAlertTo(ctx context.Context, channel, audience, recipient, templateID string, variables map[string]string, key string)
}

// SupplierStore keeps the mirror of the supplier master.
type SupplierStore interface {
	UpsertSupplierParty(ctx context.Context, p models.SupplierParty) error
}

// Handler implements platformevents.Handler.
type Handler struct {
	Store            Store
	Suppliers        SupplierStore // optional: nil ignores supplier events
	Notify           Notifier      // optional
	DefaultRecipient func() string
}

// Handle ignores every event type except procurement's governance outcomes.
func (h *Handler) Handle(ctx context.Context, env platformevents.Envelope) error {
	var status string
	switch env.Type {
	case TypeVendorUpserted:
		return h.handleVendorUpserted(ctx, env)
	case TypeGovRequisitionApproved:
		status = models.ProcurementApproved
	case TypeGovRequisitionRejected:
		status = models.ProcurementRejected
	default:
		return nil
	}
	ref := str(env.Data, "requisitionRef")
	if ref == "" {
		return platformevents.Permanent(fmt.Errorf("%s %s: requisitionRef missing", env.Type, env.ID))
	}
	o := persistence.ProcurementOutcome{
		Ref:                      ref,
		Status:                   status,
		ProcurementRequisitionID: str(env.Data, "procurementRequisitionId"),
		ProcurementDocNo:         str(env.Data, "procurementDocNo"),
		Note:                     str(env.Data, "reason"),
	}
	if status == models.ProcurementApproved {
		o.DecidedBy = str(env.Data, "approvedBy")
		o.DecidedAt = parseTime(str(env.Data, "approvedAt"))
	} else {
		o.DecidedBy = str(env.Data, "rejectedBy")
		o.DecidedAt = parseTime(str(env.Data, "rejectedAt"))
	}
	rq, err := h.Store.SetRequisitionProcurementOutcome(ctx, o)
	if errors.Is(err, persistence.ErrGovNotFound) {
		// Deleted here after it was sent: nothing to record, and a retry
		// cannot change that.
		slog.Warn("procurement outcome for unknown governance requisition", "ref", ref, "type", env.Type)
		return nil
	}
	if err != nil {
		return err // transient: retried by the consumer
	}
	h.notify(ctx, rq, status, env.ID)
	return nil
}

func (h *Handler) notify(ctx context.Context, rq *models.GovRequisition, status, key string) {
	if h.Notify == nil || rq == nil {
		return
	}
	recipient, audience := "", "approvals.contracts"
	if h.DefaultRecipient != nil {
		recipient = h.DefaultRecipient()
	}
	// Requester is free text; only route to it when it is an address.
	if strings.Contains(rq.Requester, "@") {
		recipient, audience = strings.TrimSpace(rq.Requester), ""
	}
	what := "Requisition " + strings.TrimSpace(rq.No)
	body := what + " was approved by procurement and can now be converted into a contract."
	if status == models.ProcurementRejected {
		body = what + " was rejected by procurement."
		if rq.ProcurementNote != "" {
			body += " Reason: " + rq.ProcurementNote
		}
	}
	h.Notify.PublishAlertTo(ctx, "", audience, recipient, "approval.decision", map[string]string{
		"Title": what + " " + strings.ToLower(status),
		"Body":  body,
	}, "procurement-outcome:"+key)
}

// handleVendorUpserted mirrors one supplier. An event without a party id names
// nothing to link to and is skipped.
func (h *Handler) handleVendorUpserted(ctx context.Context, env platformevents.Envelope) error {
	if h.Suppliers == nil {
		return nil
	}
	partyID := str(env.Data, "party_id")
	if partyID == "" {
		return nil
	}
	source := str(env.Data, "source")
	if source == "" {
		source = strings.TrimSpace(env.Source)
	}
	return h.Suppliers.UpsertSupplierParty(ctx, models.SupplierParty{
		PartyID: partyID, Code: str(env.Data, "code"), Name: str(env.Data, "name"),
		Email: str(env.Data, "email"), Phone: str(env.Data, "phone"), Currency: str(env.Data, "currency"),
		Status: str(env.Data, "status"), Source: source,
	})
}

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	switch v := m[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func parseTime(s string) *time.Time {
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}
