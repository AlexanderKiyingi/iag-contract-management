package persistence_test

import (
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// Contractors and payment certificates saved without a number get the next one,
// keep one that is sent, and never share one when saved at the same moment.
func TestNumberGivenWhenBlank(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	contractor := func(code string) string {
		id := models.NewGovID("CON")
		c, err := gs.CreateContractor(ctx, models.GovContractor{ID: id, Name: "Numbered " + id, Code: code})
		if err != nil {
			t.Error(err)
			return ""
		}
		return c.Code
	}
	certificate := func(ref string) string {
		v, err := gs.CreateValuation(ctx, models.Valuation{ID: models.NewGovID("VAL"), ContractorName: "Numbered", Reference: ref})
		if err != nil {
			t.Error(err)
			return ""
		}
		return v.Reference
	}
	for prefix, create := range map[string]func(string) string{"CTR": contractor, "PCERT": certificate} {
		// A high start, so rows other tests left behind do not matter.
		if got := create(prefix + "-7000"); got != prefix+"-7000" {
			t.Fatalf("a number that was sent became %q", got)
		}
		create("IPC 4 of 9")
		got := make([]string, 6)
		var wg sync.WaitGroup
		for i := range got {
			wg.Add(1)
			go func() { defer wg.Done(); got[i] = create(" ") }()
		}
		wg.Wait()
		sort.Strings(got)
		for i, n := range got {
			if want := fmt.Sprintf("%s-%04d", prefix, 7001+i); n != want {
				t.Fatalf("blank numbers = %v, want %s at %d", got, want, i)
			}
		}
	}
}
