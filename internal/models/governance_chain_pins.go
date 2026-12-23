package models

import (
	"errors"
	"fmt"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
)

// Chains stored with APPROVAL_CHAINS_FROM_DB.
//
// With the switch off the matrix is contracts.gov_approval_chains and a record
// follows whatever the matrix says. With it on, the matrix is the platform
// chain store: every version of every chain is loaded under its pinned key
// ("gov.payment@2") as well as the active version under the plain key, and a
// record remembers the pinned key it was raised on, so a confirmed change
// re-routes new records and leaves the ones already walking alone.

// ErrChainVersionUnavailable: a record is pinned to a chain version this
// instance cannot load (a retired version that no longer builds). The record
// is refused rather than walked on a different chain.
var ErrChainVersionUnavailable = errors.New("the approval chain version this record was raised on is not available")

// BaseChainKey drops a version pin: "gov.payment@3" -> "gov.payment".
func BaseChainKey(key string) string {
	base, _, _ := strings.Cut(key, "@")
	return base
}

// GovEngineChain is c as an engine chain, under its own key.
func GovEngineChain(c GovApprovalChain) approvalchain.Chain {
	return toEngineChain(NormalizeGovChain(c))
}

// InstallGovernanceFromEngine swaps in the chains of a chain-store engine.
// pins names the pinned key of each chain's active version. Every routed chain
// must be present and valid for this service (terminal label, minimum desks,
// no value bands, the payment authorization desk); on error the running matrix
// is left as it was.
func InstallGovernanceFromEngine(eng *approvalchain.Engine, pins map[string]string) error {
	reg := eng.Registry()
	byKey := map[string]GovApprovalChain{}
	for _, key := range reg.Keys() {
		ch, ok := reg.Get(key)
		if !ok {
			continue
		}
		byKey[key] = fromEngineChain(*ch)
	}
	for _, key := range GovernanceChainKeys {
		c, ok := byKey[key]
		if !ok {
			return fmt.Errorf("%w: chain %q is missing from the chain store", ErrGovChainInvalid, key)
		}
		if err := ValidateGovChain(c); err != nil {
			return err
		}
		pin := pins[key]
		if pin == "" {
			return fmt.Errorf("%w: chain %q has no active version", ErrGovChainInvalid, key)
		}
		if _, ok := byKey[pin]; !ok {
			return fmt.Errorf("%w: active version %q of chain %q is not loaded yet", ErrGovChainInvalid, pin, key)
		}
	}
	cp := make(map[string]string, len(pins))
	for k, v := range pins {
		cp[k] = v
	}
	currentGovMatrix.Store(&govMatrix{chains: byKey, engine: eng, pins: cp})
	return nil
}

func fromEngineChain(c approvalchain.Chain) GovApprovalChain {
	out := GovApprovalChain{
		ChainKey:             c.Key,
		Label:                c.Label,
		TerminalLabel:        c.TerminalLabel,
		NoSuccessiveApprover: c.NoSuccessiveApprover,
	}
	for _, d := range c.Desks {
		out.Desks = append(out.Desks, GovApprovalDesk{
			Desk:           string(d.Key),
			Label:          d.Label,
			RolePatterns:   append([]string(nil), d.RolePatterns...),
			RequiredPerm:   d.RequiredPerm,
			MinValue:       int64(d.MinAmount),
			AllowRequester: d.AllowRequester,
			Groups:         append([]string(nil), d.Groups...),
		})
	}
	return out
}

// GovernancePin is the pinned key a record raised now should store: the active
// version of the chain. "" when chains are not stored, so records keep the
// shape they have always had.
func GovernancePin(chainKey string) string {
	return currentGovMatrix.Load().pins[chainKey]
}

// resolveChainKey is the engine key a record walks: its own pinned version, or
// the chain's active one for a record that carries no pin.
func resolveChainKey(m *govMatrix, base, recorded string) (string, error) {
	recorded = strings.TrimSpace(recorded)
	if recorded == "" {
		return base, nil
	}
	if _, ok := m.chains[recorded]; ok {
		return recorded, nil
	}
	return "", fmt.Errorf("%w (%s)", ErrChainVersionUnavailable, recorded)
}
