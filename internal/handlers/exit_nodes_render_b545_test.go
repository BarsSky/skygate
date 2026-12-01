package handlers

// exit_nodes_render_b545_test.go — B545 (2026-12-01)
//
// The page told two opposite lies about the operator's four exit nodes: three that really
// forward IPv6 were shown «degraded» (the B544 probe demanded a MASQUERADE rule directly in
// POSTROUTING and missed Tailscale's chained SNAT), and the one v4-only relay whose ::/0
// headscale HAD approved was shown healthy while it advertised a v6 default that could not
// work. These tests execute the REAL template and pin the three separately-fixed sentences:
//
//	no uplink        → exit_nodes.health.no_ipv6_banner        (B538, unchanged)
//	route unapproved → exit_nodes.health.v6_unapproved_banner  (B545)
//	nobody measured  → exit_nodes.health.v6_unmeasured_banner  (B545)
//
// and that a zero-valued page renders none of them (a permanent banner trains the operator
// to ignore the one that matters).

import (
	"bytes"
	"strings"
	"testing"
)

func b545Data(ipv6 stubIPv6Facts) map[string]any {
	return map[string]any{
		"Nodes":        []stubExitNodeInfo{},
		"TotalCount":   0,
		"HealthyCount": 0,
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
		"IPv6":         ipv6,
	}
}

// TestExitNodesRendersB545_UnapprovedV6Banner — a relay whose ::/0 headscale never
// approved gets its own sentence and its relay names, because the fix (approve) is not the
// fix for «the host has no IPv6» (repair the host or stop advertising).
func TestExitNodesRendersB545_UnapprovedV6Banner(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{
		UnapprovedCount: 3,
		UnapprovedHosts: []string{"emilia", "karolina", "sharlotta"},
	})
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"exit_nodes.health.v6_unapproved_banner",
		"exit_nodes.health.v6_unapproved_banner_help",
		"emilia", "karolina", "sharlotta",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the unapproved-v6 banner must render %q, got:\n%s", want, got)
		}
	}
	// The host-side banner is a DIFFERENT sentence: nothing here says «no IPv6 uplink».
	if strings.Contains(got, "exit_nodes.health.no_ipv6_banner") {
		t.Errorf("the no-uplink banner rendered for an approval problem:\n%s", got)
	}
}

// TestExitNodesRendersB545_UnmeasuredV6 — «nobody measured» is informational (alert-info),
// names the relays, and must not be dressed as a failure: right after an upgrade every
// relay can be unmeasured.
func TestExitNodesRendersB545_UnmeasuredV6(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{
		UnmeasuredCount: 1,
		UnmeasuredHosts: []string{"aisha"},
	})
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"exit_nodes.health.v6_unmeasured_banner",
		"exit_nodes.health.v6_unmeasured_banner_help",
		"aisha",
		"alert-info",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the unmeasured-v6 sentence must render %q, got:\n%s", want, got)
		}
	}
}

// TestExitNodesRendersB545_EvidenceStillRendered — the B544 half must survive the move to
// `.IPv6.Evidence`: the per-relay pieces are what turns a verdict into a fix.
func TestExitNodesRendersB545_EvidenceStillRendered(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{
		NoCount: 1,
		Evidence: []stubIPv6EvidenceRow{
			{Host: "aisha", Detail: "SKYGATE_UPLINK_V6_DETAIL addr=0 route=0 fwd=1 nat=0 fw6=1 dial=2"},
		},
	})
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"exit_nodes.health.no_ipv6_banner",
		"exit_nodes.health.no_ipv6_evidence_help",
		"aisha",
		"addr=0 route=0",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the evidence block must render %q, got:\n%s", want, got)
		}
	}
}

// TestExitNodesRendersB545_NoV6BannersWhenNothing — silence is the correct output for a
// fleet with nothing to report.
func TestExitNodesRendersB545_NoV6BannersWhenNothing(t *testing.T) {
	tpl := loadExitNodesBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", b545Data(stubIPv6Facts{})); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, unwanted := range []string{
		"exit_nodes.health.no_ipv6_banner",
		"exit_nodes.health.v6_unapproved_banner",
		"exit_nodes.health.v6_unmeasured_banner",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("%q rendered with a zero-valued facts set:\n%s", unwanted, got)
		}
	}
}

// TestExitNodesRendersB545_RowBadgeForUnapprovedV6 — the row-level counterpart: the routes
// cell marks the relay whose ::/0 is not approved, and only that relay.
func TestExitNodesRendersB545_RowBadgeForUnapprovedV6(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{})
	data["Nodes"] = []stubExitNodeInfo{
		{
			NodeID: "1", Hostname: "emilia", Enabled: true,
			RouteCount: 2, ApprovedRoutesOK: true,
			AdvertisesV4Default: true, AdvertisesV6Default: true,
			ApprovedV6Default: false,
		},
		{
			NodeID: "2", Hostname: "karolina", Enabled: true,
			RouteCount: 2, ApprovedRoutesOK: true,
			AdvertisesV4Default: true, AdvertisesV6Default: true,
			ApprovedV6Default: true,
		},
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	if n := strings.Count(got, "exit_nodes.health.v6_not_approved"); n < 2 {
		// one occurrence is the badge label, one the tooltip key
		t.Errorf("the v6-unapproved badge rendered %d time(s), want the badge + its tooltip:\n%s", n, got)
	}
	// The approved relay must not carry the badge: count the label key only.
	if n := strings.Count(got, ">exit_nodes.health.v6_not_approved<"); n != 1 {
		t.Errorf("the v6-unapproved badge label rendered %d time(s), want exactly 1 (emilia):\n%s", n, got)
	}
}
