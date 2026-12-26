package models

import "strings"

// ApprovalsAudience is the shared contracts approvals list. Each step has a
// list of its own under it (see GovApprovalDesk.Audience); the notifications
// service uses this one while a step's list is empty.
const ApprovalsAudience = "approvals.contracts"

// ContractApprovalAudience is the list told that a contract is under review.
const ContractApprovalAudience = ApprovalsAudience + ".contract_approval"

// PaymentPaidDesk is a payment's last step: Finance recording that the money
// has gone out.
const PaymentPaidDesk = "Paid"

// Audience is the address list for whoever holds this step, e.g.
// approvals.contracts.payment_finance_review. It follows the step's
// permission, so it survives a change of the step's label.
func (d GovApprovalDesk) Audience() string {
	return ApprovalsAudience + "." + strings.TrimPrefix(d.RequiredPerm, "contracts.approve_")
}

// WaitingDesk is the step a record sits on: chain is one of the ChainGov keys,
// recorded the version the record was raised on. False when nothing is left to
// sign.
func WaitingDesk(chain, recorded string, stage int) (GovApprovalDesk, bool) {
	m := currentGovMatrix.Load()
	key, err := resolveChainKey(m, chain, recorded)
	if err != nil {
		return GovApprovalDesk{}, false
	}
	desks := m.chains[key].Desks
	if stage < 0 || stage >= len(desks) {
		return GovApprovalDesk{}, false
	}
	return desks[stage], true
}
