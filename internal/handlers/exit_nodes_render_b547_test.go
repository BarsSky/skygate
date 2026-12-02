package handlers

// exit_nodes_render_b547_test.go — B547 (2026-12-01)
//
// The MTU facts must reach the page: a relay whose interface says 1500 while its provider
// path is 1456 and whose kernel MTU probing is off is the relay whose IPv6 verdict flaps
// (measured on the live fleet). The banner names the relay and repeats the measured line;
// a fleet with no such relay renders nothing (a permanent banner trains the operator to
// ignore the one that matters).

import (
	"bytes"
	"strings"
	"testing"
)

func TestExitNodesRendersB547_MtuRiskBanner(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{
		MTURiskCount: 1,
		MTU: []stubMTURow{
			{Host: "emilia", Detail: "iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0", Risk: true},
			{Host: "karolina", Detail: "iface=enp0s3 ifmtu=1500 pmtu6=0 probing=1 clamp4=0 clamp6=0", Risk: false},
		},
	})
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"exit_nodes.health.mtu_risk_banner",
		"exit_nodes.health.mtu_risk_banner_help",
		"emilia",
		"pmtu6=1456",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the MTU risk banner must render %q, got:\n%s", want, got)
		}
	}
	// The healthy relay's line must NOT be rendered inside the risk banner: the banner is
	// about the relay that has the problem, and mixing the others in would bury it.
	if strings.Contains(got, "karolina</code>") {
		t.Errorf("the risk banner must not list a relay without the black-hole combination:\n%s", got)
	}
}

func TestExitNodesRendersB547_NoMtuBannerWhenHealthy(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := b545Data(stubIPv6Facts{
		MTU: []stubMTURow{{Host: "karolina", Detail: "iface=enp0s3 ifmtu=1500 pmtu6=0 probing=1 clamp4=1 clamp6=1", Risk: false}},
	})
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	if strings.Contains(buf.String(), "exit_nodes.health.mtu_risk_banner") {
		t.Errorf("the MTU banner rendered with no relay at risk:\n%s", buf.String())
	}
}
