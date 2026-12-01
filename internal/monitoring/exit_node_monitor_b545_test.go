// exit_node_monitor_b545_test.go — B545 (2026-12-01)
//
// The operator's fleet had four exit nodes: three flagged `degraded` while online and
// carrying traffic, one shown healthy while its IPv6 could not work at all. Two separate
// lies with one root: the page judged the HOST but never judged the ROUTE.
//
//   - The three v6-capable relays ADVERTISED ::/0 and headscale had never APPROVED it, so
//     no client received the v6 default through them. State was "online".
//   - The one relay with an approved ::/0 had no global IPv6 at all (its probe answered
//     `noaddr`) — the black-hole case B538 exists for. State was "online" because a relay
//     whose probe cannot run is "unknown", and unknown must not accuse.
//
// B545 makes the unapproved route its own degraded case: a relay that promises ::/0 and
// cannot deliver it (because the control plane withholds it) is not a usable exit node for
// a v6-first app, which is exactly the user-visible symptom.
package monitoring

import (
	"testing"
	"time"

	"skygate/internal/headscale"
)

func b545Node(available, approved []string) headscale.NodeView {
	return headscale.NodeView{
		ID:              "1",
		Hostname:        "karolina",
		Online:          true,
		LastSeen:        time.Now().UTC().Format(time.RFC3339),
		IsExitNode:      true,
		Tags:            []string{"tag:exit-node"},
		AvailableRoutes: available,
		ApprovedRoutes:  approved,
	}
}

// TestB545_UnapprovedV6DefaultIsDegraded — measured ::/0 on the host, approved only for
// v4: clients cannot use IPv6 through it, so it must not read as healthy.
func TestB545_UnapprovedV6DefaultIsDegraded(t *testing.T) {
	m, _ := newMonitor(t, &fakeHeadscaleClient{}, nil)
	n := b545Node([]string{"0.0.0.0/0", "::/0"}, []string{"0.0.0.0/0"})
	got, ok := m.computeSnapshot(n, time.Now().UTC(), headscale.UplinkYes)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "degraded" {
		t.Errorf("State = %q, want degraded — ::/0 is advertised but not approved, so no client gets v6", got.State)
	}
	if got.Healthy {
		t.Error("Healthy = true, want false")
	}
}

// TestB545_ApprovedV6DefaultIsOnline — the control-plane half is satisfied: approved v6
// plus a measured working path is a working relay.
func TestB545_ApprovedV6DefaultIsOnline(t *testing.T) {
	m, _ := newMonitor(t, &fakeHeadscaleClient{}, nil)
	n := b545Node([]string{"0.0.0.0/0", "::/0"}, []string{"0.0.0.0/0", "::/0"})
	got, ok := m.computeSnapshot(n, time.Now().UTC(), headscale.UplinkYes)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want online", got.State)
	}
	if !got.Healthy {
		t.Error("Healthy = false, want true")
	}
}

// TestB545_V4OnlyRelayIsNotJudgedForV6 — a relay that does not advertise ::/0 promises
// nothing, so «approved or not» must not give it a verdict. Otherwise every v4-only host
// would sit permanently degraded for a route it never offered.
func TestB545_V4OnlyRelayIsNotJudgedForV6(t *testing.T) {
	m, _ := newMonitor(t, &fakeHeadscaleClient{}, nil)
	n := b545Node([]string{"0.0.0.0/0"}, []string{"0.0.0.0/0"})
	got, ok := m.computeSnapshot(n, time.Now().UTC(), headscale.UplinkNo)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want online — a v4-only relay advertises no ::/0 to withhold", got.State)
	}
}

// TestB545_UnknownPathDoesNotAccuse — the B538 safety rule, restated: an unmeasured path
// with an approved route stays online (the page says «не измерено», see /admin/exit-nodes).
func TestB545_UnknownPathDoesNotAccuse(t *testing.T) {
	m, _ := newMonitor(t, &fakeHeadscaleClient{}, nil)
	n := b545Node([]string{"0.0.0.0/0", "::/0"}, []string{"0.0.0.0/0", "::/0"})
	got, ok := m.computeSnapshot(n, time.Now().UTC(), headscale.UplinkUnknown)
	if !ok {
		t.Fatal("computeSnapshot: ok = false, want true")
	}
	if got.State != "online" {
		t.Errorf("State = %q, want online — an unreadable probe must not degrade a relay", got.State)
	}
}
