package models

import (
	"errors"
	"testing"
)

func TestZoneContractDeletableOnlyInPlanningUnpaid(t *testing.T) {
	cases := []struct {
		c  Contract
		ok bool
	}{
		{Contract{No: "C1", Status: StatusPlanning}, true},
		{Contract{No: "C2"}, true},
		{Contract{No: "C3", Status: StatusActive}, false},
		{Contract{No: "C4", Status: StatusComplete}, false},
		{Contract{No: "C5", Status: StatusPlanning, Paid: 10}, false},
		{Contract{No: "C6", Status: StatusPlanning, Prog: 5}, false},
	}
	for _, tc := range cases {
		err := contractDeletable(tc.c)
		var r *RefusedError
		if tc.ok && err != nil || !tc.ok && !errors.As(err, &r) {
			t.Errorf("%s: err = %v, want ok=%v", tc.c.No, err, tc.ok)
		}
	}
}
