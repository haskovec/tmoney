package investment

import (
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// Corporate actions as tmoney recorded them before HIGH-17.
//
// A spin-off or a merger then changed every lot and position that was there
// when it ran, whatever its date, and refused nothing about its date. A file
// can still hold one, and the guards of CRIT-17 still protect its rows, so
// these helpers write one the old way to test them. Merger and SpinOff now
// refuse such a date (corporate_action_datescope.go).

// legacySpinOff writes a spin-off of every open lot and every position of the
// parent, as SpinOff did before HIGH-17.
func legacySpinOff(t *testing.T, env *testCAServiceEnv, parent, child types.ID, date types.Date, params SpinOffParams, spinOffPrice types.Money) *CorporateAction {
	t.Helper()
	paramsJSON, err := params.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	ca := NewCorporateAction(ActionTypeSpinOff, parent, date, paramsJSON)
	ca.SetTargetSecurity(child)
	if err := env.caSvc.runInTx(t.Context(), func(b *CorporateActionService) error {
		lots, err := b.lotRepo.GetOpenLotsBySecurity(t.Context(), parent)
		if err != nil {
			return err
		}
		all, err := b.positionRepo.GetPositionsBySecurity(t.Context(), parent)
		if err != nil {
			return err
		}
		var positions []*Position
		for _, pos := range all {
			usesLots, err := b.accountUsesLotsFor(t.Context(), pos.AccountID, parent)
			if err != nil {
				return err
			}
			if !usesLots {
				positions = append(positions, pos)
			}
		}
		return b.applySpinOff(t.Context(), ca, params, spinOffPrice, lots, positions)
	}); err != nil {
		t.Fatalf("legacy SpinOff() error = %v", err)
	}
	return ca
}

// legacyMerger writes a merger of every open lot and every position of the
// source, as Merger did before HIGH-17.
func legacyMerger(t *testing.T, env *testCAServiceEnv, source, target types.ID, date types.Date, params MergerParams) *CorporateAction {
	t.Helper()
	paramsJSON, err := params.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON() error = %v", err)
	}
	ca := NewCorporateAction(ActionTypeMerger, source, date, paramsJSON)
	ca.SetTargetSecurity(target)
	if err := env.caSvc.runInTx(t.Context(), func(b *CorporateActionService) error {
		return b.applyMerger(t.Context(), ca, params.ExchangeRatio.Decimal(), params)
	}); err != nil {
		t.Fatalf("legacy Merger() error = %v", err)
	}
	return ca
}
