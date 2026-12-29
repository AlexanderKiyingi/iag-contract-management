package models

import (
	"sort"
	"time"
)

// Payment states as other services see them. The desks in between are this
// service's own; what the others need is whether finance has been told to pay
// and whether it has been paid.
const (
	PaymentInApproval = "In approval"
	PaymentAuthorized = "Authorized"
	PaymentPaid       = "Paid"
)

// PaymentPosition is where a contract's payments stand: every payment raised,
// and the sums per currency. It is worked out from the records each time and
// always sent whole, so a copy that missed an event, or was linked late, is
// right again after the next one.
type PaymentPosition struct {
	// AsOf is when the records were read. A copy keeps the newest.
	AsOf       string                 `json:"asOf"`
	Currencies []CurrencyPosition     `json:"currencies"`
	Payments   []PaymentPositionEntry `json:"payments"`
}

// CurrencyPosition is one currency's figures. Amounts in different currencies
// are never added together. InApproval, Authorized and Paid are net of
// retention, and Authorized includes what has since been paid.
type CurrencyPosition struct {
	Currency          string `json:"currency"`
	Value             int64  `json:"value"`
	Scheduled         int64  `json:"scheduled"` // milestone values
	InApproval        int64  `json:"inApproval"`
	Authorized        int64  `json:"authorized"`
	Paid              int64  `json:"paid"`
	RetentionHeld     int64  `json:"retentionHeld"`
	RetentionReleased int64  `json:"retentionReleased"`
}

// PaymentPositionEntry is one payment.
type PaymentPositionEntry struct {
	PaymentID       string `json:"paymentId"`
	Milestone       string `json:"milestone"`
	Currency        string `json:"currency"`
	Amount          int64  `json:"amount"`
	RetentionAmount int64  `json:"retentionAmount"`
	Payable         int64  `json:"payable"`
	Status          string `json:"status"`
	At              string `json:"at"` // when it last moved
}

// PositionStatus is the payment's state for other services.
// It goes by who has signed, not by Status: that names the desk the payment is
// waiting at, and the last desk is called "Paid" before anyone has paid.
func (p GovPayment) PositionStatus() string {
	signed := len(p.History) > 0
	for _, h := range p.History {
		if h.By == "" {
			signed = false
			break
		}
	}
	switch {
	case signed:
		return PaymentPaid
	case p.Authorized():
		return PaymentAuthorized
	}
	return PaymentInApproval
}

// NewPaymentPosition works out a contract's position. The main currency comes
// first, then the others by code.
func NewPaymentPosition(c GovContract, milestones []GovMilestone, payments []GovPayment, releases []GovRetentionRelease, asOf time.Time) PaymentPosition {
	main := c.MainCurrency()
	by := map[string]*CurrencyPosition{main: {Currency: main, Value: c.Value}}
	in := func(cur string) *CurrencyPosition {
		cur = c.EffectiveCurrency(cur)
		if by[cur] == nil {
			by[cur] = &CurrencyPosition{Currency: cur}
		}
		return by[cur]
	}
	for cur, v := range c.OtherValues {
		in(cur).Value += v
	}
	names := map[string]string{}
	for _, m := range milestones {
		names[m.ID] = m.Name
		in(m.Currency).Scheduled += m.Value
	}
	out := PaymentPosition{
		AsOf: asOf.UTC().Format("2006-01-02T15:04:05.000000Z07:00"), Payments: []PaymentPositionEntry{},
	}
	for _, p := range payments {
		status, cp := p.PositionStatus(), in(p.Currency)
		switch status {
		case PaymentPaid:
			cp.Paid += p.Payable
			cp.Authorized += p.Payable
		case PaymentAuthorized:
			cp.Authorized += p.Payable
		default:
			cp.InApproval += p.Payable
		}
		out.Payments = append(out.Payments, PaymentPositionEntry{
			PaymentID: p.ID, Milestone: names[p.MilestoneID], Currency: cp.Currency,
			Amount: p.Amount, RetentionAmount: p.RetentionAmount(), Payable: p.Payable,
			Status: status, At: p.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	for _, r := range releases {
		in(r.Currency).RetentionReleased += r.Amount
	}
	for cur, cp := range by {
		cp.RetentionHeld = RetentionHeld(c, payments, releases, cur)
		out.Currencies = append(out.Currencies, *cp)
	}
	sort.Slice(out.Currencies, func(i, j int) bool {
		a, b := out.Currencies[i].Currency, out.Currencies[j].Currency
		if (a == main) != (b == main) {
			return a == main
		}
		return a < b
	})
	return out
}
