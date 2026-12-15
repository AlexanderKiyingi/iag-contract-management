package controllers

import "testing"

func TestContractorActive(t *testing.T) {
	for status, want := range map[string]bool{
		"": true, "Active": true, " active ": true, "Inactive": false, "Blacklisted": false,
	} {
		if got := contractorActive(status); got != want {
			t.Errorf("%q: got %v, want %v", status, got, want)
		}
	}
}
