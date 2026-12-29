package models

import (
	"testing"
	"time"
)

func TestPaymentPosition(t *testing.T) {
	c := GovContract{ID: "c1", Value: 1000, Currency: "UGX", OtherValues: map[string]int64{"USD": 50}}
	steps := func(signed int) []PaymentStep {
		s := []PaymentStep{{Step: "Finance Review"}, {Step: PaymentAuthorizationDesk}, {Step: "Payment Completed"}}
		for i := 0; i < signed; i++ {
			s[i].By = "someone"
		}
		return s
	}
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	pay := func(id, ms, cur string, amount int64, signed int) GovPayment {
		p := GovPayment{ID: id, MilestoneID: ms, ContractID: "c1", Amount: amount, Retention: 10, Currency: cur, History: steps(signed), UpdatedAt: at}
		p.RecomputePayable()
		return p
	}
	got := NewPaymentPosition(c,
		[]GovMilestone{{ID: "m1", Name: "Slab", Value: 400}, {ID: "m2", Name: "Roof", Value: 300, Currency: "UGX"}, {ID: "m3", Name: "Pump", Value: 50, Currency: "USD"}},
		[]GovPayment{pay("p1", "m1", "", 400, 3), pay("p2", "m2", "UGX", 300, 2), pay("p3", "m3", "USD", 50, 1)},
		[]GovRetentionRelease{{ContractID: "c1", Amount: 25, Currency: "UGX"}}, at)

	want := []CurrencyPosition{
		// Retention held: 40 + 30 withheld, less 25 released.
		{Currency: "UGX", Value: 1000, Scheduled: 700, Authorized: 630, Paid: 360, RetentionHeld: 45, RetentionReleased: 25},
		// Not authorized yet, so nothing is held on it.
		{Currency: "USD", Value: 50, Scheduled: 50, InApproval: 45},
	}
	if len(got.Currencies) != len(want) {
		t.Fatalf("currencies = %+v", got.Currencies)
	}
	for i := range want {
		if got.Currencies[i] != want[i] {
			t.Errorf("currency %d = %+v, want %+v", i, got.Currencies[i], want[i])
		}
	}
	for i, s := range []string{PaymentPaid, PaymentAuthorized, PaymentInApproval} {
		if got.Payments[i].Status != s {
			t.Errorf("payment %d status = %q, want %q", i, got.Payments[i].Status, s)
		}
	}
	if p := got.Payments[0]; p.Milestone != "Slab" || p.Currency != "UGX" || p.RetentionAmount != 40 || p.Payable != 360 {
		t.Errorf("payment = %+v", p)
	}
	if got.AsOf != "2026-12-29T12:00:00.000000Z" {
		t.Errorf("asOf = %s", got.AsOf)
	}
}

// A contract with nothing raised still sends a position, so a copy can say
// "none" and drop payments that are gone.
func TestPaymentPositionEmpty(t *testing.T) {
	got := NewPaymentPosition(GovContract{ID: "c1", Value: 5}, nil, nil, nil, time.Now())
	if got.Payments == nil || len(got.Payments) != 0 || len(got.Currencies) != 1 || got.Currencies[0].Currency != BaseCurrency || got.Currencies[0].Value != 5 {
		t.Fatalf("position = %+v", got)
	}
}
