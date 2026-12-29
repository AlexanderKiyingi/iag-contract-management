package controllers

import (
	"testing"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

func TestContractSyncDataCarriesTheWholeContract(t *testing.T) {
	c := models.GovContract{
		ID: "GCT-1", Number: "IAG/WRK/2026/001", Name: "Perimeter wall",
		Contractor: "Matovu Engineering", ContractorID: "GCON-1",
		Type: "Works", Department: "Estates", StartDate: "2026-01-05", EndDate: "2026-06-30",
		Value: 50_000_000, Currency: "", OtherValues: nil, Status: models.GovActive,
		PM: "Ann Akello", ManagerEmail: "ann@iag.test",
		UpdatedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC),
	}
	d := contractSyncData(c, "party-9")
	want := map[string]any{
		"contractId": "GCT-1", "number": "IAG/WRK/2026/001", "name": "Perimeter wall",
		"contractor": "Matovu Engineering", "contractorId": "GCON-1", "partyId": "party-9",
		"startDate": "2026-01-05", "endDate": "2026-06-30", "status": "Active",
		"currency": "UGX", // blank is UGX, as everywhere else
	}
	for k, v := range want {
		if d[k] != v {
			t.Errorf("%s = %v, want %v", k, d[k], v)
		}
	}
	if d["managerName"] != "Ann Akello" {
		t.Errorf("managerName = %v", d["managerName"])
	}
	for k, v := range d {
		if v == "ann@iag.test" {
			t.Errorf("%s carries the manager's address to other services", k)
		}
	}
	if d["value"] != int64(50_000_000) {
		t.Errorf("value = %v", d["value"])
	}
	if ov, ok := d["otherValues"].(map[string]int64); !ok || ov == nil {
		t.Errorf("otherValues = %#v, want an empty map, never null", d["otherValues"])
	}
	if d["updatedAt"] != "2026-12-16T09:00:00.000000Z" {
		t.Errorf("updatedAt = %v", d["updatedAt"])
	}
}
