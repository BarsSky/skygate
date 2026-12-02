// exit_nodes_b545_test.go — B545 (2026-12-01)
//
// The page must answer three DIFFERENT IPv6 questions and never fold them together:
//
//  1. the host has no IPv6 at all            → probe said no  (B538 banner)
//  2. the host can route, the route is not   → advertised ::/0, not approved
//     approved in headscale                     (B545: clients get nothing through it)
//  3. nobody measured anything               → no verdict, no evidence
//     (B545: «не измерено» ≠ «работает»)
//
// Case 3 is the one that kept a v4-only relay green for weeks: its probe never ran (no
// reachable ssh target), the stored verdict stayed unknown, and the page drew a healthy
// row while the relay advertised a v6 default it could not keep.
package admin

import (
	"strings"
	"testing"

	"skygate/internal/db"
)

func TestB545_IPv6FactsThreeQuestions(t *testing.T) {
	rows := []db.ExitServer{
		{Hostname: "emilia", IPv6Uplink: db.RelayIPv6Yes},
		{Hostname: "aisha", IPv6Uplink: db.RelayIPv6No},
		{Hostname: "sharlotta", IPv6Uplink: db.RelayIPv6Unknown},
	}
	nodes := []ExitNodeInfo{
		// emilia: host path measured OK, but headscale never approved ::/0.
		{Hostname: "emilia", AdvertisesV6Default: true, ApprovedV6Default: false},
		// aisha: v4-only host whose ::/0 IS approved — the black hole B538 is about.
		{Hostname: "aisha", AdvertisesV6Default: true, ApprovedV6Default: true},
		// sharlotta: advertises ::/0, approved, and NOTHING has measured the path.
		{Hostname: "sharlotta", AdvertisesV6Default: true, ApprovedV6Default: true},
		// a v4-only relay that advertises no ::/0: nothing to judge.
		{Hostname: "v4only", AdvertisesV6Default: false},
	}
	evidence := map[string]string{
		"aisha": "SKYGATE_UPLINK_V6_DETAIL addr=0 route=0 fwd=1 nat=0 fw6=1 dial=2",
	}
	facts := buildIPv6Facts(nodes, rows, evidence, nil)

	if facts.NoCount != 1 {
		t.Errorf("NoCount = %d, want 1 (aisha)", facts.NoCount)
	}
	if facts.UnapprovedCount != 1 || len(facts.UnapprovedHosts) != 1 || facts.UnapprovedHosts[0] != "emilia" {
		t.Errorf("unapproved = %d %v, want 1 [emilia]", facts.UnapprovedCount, facts.UnapprovedHosts)
	}
	if facts.UnmeasuredCount != 1 || len(facts.UnmeasuredHosts) != 1 || facts.UnmeasuredHosts[0] != "sharlotta" {
		t.Errorf("unmeasured = %d %v, want 1 [sharlotta]", facts.UnmeasuredCount, facts.UnmeasuredHosts)
	}
	if len(facts.Evidence) != 1 || facts.Evidence[0].Host != "aisha" {
		t.Errorf("evidence = %v, want the aisha line", facts.Evidence)
	}
	if !strings.Contains(facts.Evidence[0].Detail, "addr=0") {
		t.Errorf("evidence detail = %q, want the measured pieces", facts.Evidence[0].Detail)
	}
}

// TestB545_MeasuredRelayIsNotUnmeasured — a stored verdict or an evidence line counts as
// measured even when the host says no: the question is «did anybody look», not «is it ok».
func TestB545_MeasuredRelayIsNotUnmeasured(t *testing.T) {
	rows := []db.ExitServer{
		{Hostname: "no-v6", IPv6Uplink: db.RelayIPv6No},
		{Hostname: "evidence-only", IPv6Uplink: db.RelayIPv6Unknown},
	}
	nodes := []ExitNodeInfo{
		{Hostname: "no-v6", AdvertisesV6Default: true, ApprovedV6Default: true},
		{Hostname: "evidence-only", AdvertisesV6Default: true, ApprovedV6Default: true},
	}
	evidence := map[string]string{"evidence-only": "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=2"}
	facts := buildIPv6Facts(nodes, rows, evidence, nil)
	if facts.UnmeasuredCount != 0 {
		t.Errorf("UnmeasuredCount = %d %v, want 0 — both relays were measured", facts.UnmeasuredCount, facts.UnmeasuredHosts)
	}
	if facts.NoCount != 1 {
		t.Errorf("NoCount = %d, want 1", facts.NoCount)
	}
}

// TestB545_HostnameMatchingIsCaseInsensitive — headscale lower-cases hostnames and the
// operator's rows do not always match; a case-sensitive join silently splits the two
// halves and reports a measured relay as unmeasured.
func TestB545_HostnameMatchingIsCaseInsensitive(t *testing.T) {
	rows := []db.ExitServer{{Hostname: "Karolina", IPv6Uplink: db.RelayIPv6Yes}}
	nodes := []ExitNodeInfo{{Hostname: "karolina", AdvertisesV6Default: true, ApprovedV6Default: true}}
	facts := buildIPv6Facts(nodes, rows, nil, nil)
	if facts.UnmeasuredCount != 0 {
		t.Errorf("UnmeasuredCount = %d, want 0 — the same host, two spellings", facts.UnmeasuredCount)
	}
}
