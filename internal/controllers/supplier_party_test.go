package controllers

import (
	"net/http/httptest"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

func TestValidPartyID(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"  ", "", true},
		{"6F1C1B7E-0000-4000-8000-000000000001", "6f1c1b7e-0000-4000-8000-000000000001", true},
		{"Builder Ltd", "", false},
	} {
		w := httptest.NewRecorder()
		got, ok := validPartyID(w, tc.in)
		if got != tc.want || ok != tc.ok || (!ok && w.Code != 400) {
			t.Fatalf("validPartyID(%q) = %q,%v (code %d)", tc.in, got, ok, w.Code)
		}
	}
}

func TestContractorPatchCarriesPartyID(t *testing.T) {
	c := models.GovContractor{Name: "A", PartyID: "old"}
	empty := ""
	models.GovContractorPatch{}.ApplyTo(&c)
	if c.PartyID != "old" {
		t.Fatal("absent partyId changed the link")
	}
	models.GovContractorPatch{PartyID: &empty}.ApplyTo(&c)
	if c.PartyID != "" {
		t.Fatal("empty partyId did not unlink")
	}
}
