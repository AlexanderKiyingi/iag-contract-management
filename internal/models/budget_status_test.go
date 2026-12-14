package models

import "testing"

func TestNormalizeBudgetStatus(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "open": BudgetOpen, " Active ": BudgetOpen, "CLOSED": BudgetClosed, "inactive": BudgetClosed,
	} {
		if got, ok := NormalizeBudgetStatus(in); !ok || got != want {
			t.Errorf("%q: got %q ok=%v, want %q", in, got, ok, want)
		}
	}
	if _, ok := NormalizeBudgetStatus("frozen"); ok {
		t.Error("frozen accepted")
	}
}
