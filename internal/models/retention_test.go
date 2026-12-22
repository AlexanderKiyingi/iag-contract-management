package models

import "testing"

func TestRetentionAmountAddsUpWithTruncation(t *testing.T) {
	// 7% of 1,001 truncates the net, so retention absorbs the odd shilling.
	p := NewPayment("P", "M", "C", 1001, 7)
	if p.Payable != 930 || p.RetentionAmount() != 71 || p.Payable+p.RetentionAmount() != p.Amount {
		t.Fatalf("payable %d retention %d", p.Payable, p.RetentionAmount())
	}
	if q := NewPayment("P", "M", "C", 1000, 0); q.RetentionAmount() != 0 {
		t.Fatalf("no retention expected, got %d", q.RetentionAmount())
	}
}

func TestRetentionHeldCountsAuthorizedOnlyAndNeverNegative(t *testing.T) {
	c := GovContract{ID: "C"}
	auth := NewPayment("P1", "M1", "C", 1000, 10)
	auth.History = []PaymentStep{{Step: PaymentAuthorizationDesk, By: "someone"}}
	pending := NewPayment("P2", "M2", "C", 1000, 10)
	usd := NewPayment("P3", "M3", "C", 1000, 10)
	usd.Currency = "USD"
	usd.History = auth.History
	pays := []GovPayment{auth, pending, usd}
	if got := RetentionHeld(c, pays, nil, ""); got != 100 {
		t.Fatalf("UGX held = %d, want 100 (pending payment and USD one excluded)", got)
	}
	if got := RetentionHeld(c, pays, nil, "usd"); got != 100 {
		t.Fatalf("USD held = %d", got)
	}
	rels := []GovRetentionRelease{{Amount: 60}, {Amount: 60}}
	if got := RetentionHeld(c, pays, rels, ""); got != 0 {
		t.Fatalf("over-released held = %d, want 0", got)
	}
}
