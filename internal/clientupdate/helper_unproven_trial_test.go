//go:build !windows

package clientupdate

import "testing"

func TestUnprovenRunningHelperDoesNotCountOrSettleTrial(t *testing.T) {
	i := settledTrialFixture(t, revisionA)
	installTrialHelper(t, i, revisionB)
	before, found, err := i.activeHelperTrial()
	if err != nil || !found {
		t.Fatalf("missing fixture trial: %v %v", found, err)
	}
	restored, receipt, err := i.StartHelper(t.Context(), revisionB, fixtureHelperKey, nil)
	if restored || receipt != "" || err != nil {
		t.Fatalf("unproven running identity obtained credit: %v %q %v", restored, receipt, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionB, receipt); err != nil {
		t.Fatal(err)
	}
	after, found, err := i.activeHelperTrial()
	if err != nil || !found || after.ID != before.ID || after.Starts != before.Starts || len(after.StartsByHelper) != len(before.StartsByHelper) {
		t.Fatalf("unproven process altered trial: before=%+v after=%+v err=%v", before, after, err)
	}
	status, err := i.Status()
	if err != nil || !status.HelperOnTrial {
		t.Fatalf("unproven trial reported settled: %+v %v", status, err)
	}
	if _, proofErr := RunningHelperIdentity(); proofErr != nil && status.HelperTrialUnavailable == "" {
		t.Fatal("status omitted unavailable proof reason")
	}
}
