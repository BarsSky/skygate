package admin

// devices_dataplane_b549_test.go ? B549 (2026-12-05)
//
// Two pure helpers carry the page: the dead-rule counting MOVED here from the
// budgeted GetAdminDevices (so the invariant must be proven unchanged), and the
// de-duplication that keeps a banner honest when one phone has two live
// registrations.

import (
	"reflect"
	"testing"

	"skygate/internal/db"
)

func TestB549_DeadRuleCountingIsUnchanged(t *testing.T) {
	rules := []db.DeviceRule{
		{DeviceName: "alpha", ExitNodeID: "emilia"},   // matches the pin ? applies
		{DeviceName: "ALPHA", ExitNodeID: "karolina"}, // a DIFFERENT relay ? dead
		{DeviceName: "beta", ExitNodeID: "emilia"},    // no pin ? applicable
		{DeviceName: "", ExitNodeID: "emilia"},        // unattributable ? ignored
	}
	pref := map[string]string{"alpha": "emilia"}
	got := deadRulesByHostname(rules, pref)
	if got["alpha"] != 1 {
		t.Errorf("alpha dead rules = %d, want 1 (only the differing relay counts)", got["alpha"])
	}
	if got["beta"] != 0 {
		t.Errorf("beta dead rules = %d, want 0 (no pin means any relay may take effect)", got["beta"])
	}
	if _, ok := got[""]; ok {
		t.Error("a rule with no hostname was bucketed")
	}
}

func TestB549_UniqueFoldHostsKeepsOneRowPerTunnel(t *testing.T) {
	got := uniqueFoldHosts([]string{"skybars-1", "SKYBARS-1", "a71", "", "skybars-secure"})
	want := []string{"a71", "SKYBARS-1", "skybars-secure"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("uniqueFoldHosts = %v, want %v", got, want)
	}
	if got := uniqueFoldHosts(nil); got != nil {
		t.Errorf("uniqueFoldHosts(nil) = %v, want nil", got)
	}
}
