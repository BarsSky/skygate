// mtu_b547_test.go — B547 (2026-12-01)
//
// The live case, verbatim from emilia: interface 1500, learned path MTU 1456, TCP MTU
// probing 0, no MSS clamp. `ping -s 1408` (1456 bytes) passes and `-s 1410` fails; the TLS
// handshakes on top of that path stall whenever the ICMPv6 PTB is lost — which is exactly
// the "verdict flaps" the operator saw, and the "some sites hang" a phone sees when that
// relay is its exit node.
package headscale

import (
	"strings"
	"testing"
)

func TestB547_ParseAndRisk(t *testing.T) {
	cases := []struct {
		name string
		line string
		want MTUEvidence
		risk bool
	}{
		{
			name: "the live emilia shape",
			line: "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0",
			want: MTUEvidence{Iface: "enp0s3", IFMTU: 1500, PMTU6: 1456, Probing: "0"},
			risk: true,
		},
		{
			name: "probing on is the fix, same numbers",
			line: "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=1 clamp4=1 clamp6=1",
			want: MTUEvidence{Iface: "enp0s3", IFMTU: 1500, PMTU6: 1456, Probing: "1", Clamp4: 1, Clamp6: 1},
			risk: false,
		},
		{
			name: "full-size path, probing off — nothing to black-hole",
			line: "SKYGATE_MTU_DETAIL iface=eth0 ifmtu=1500 pmtu6=0 probing=0 clamp4=0 clamp6=0",
			want: MTUEvidence{Iface: "eth0", IFMTU: 1500, Probing: "0"},
			risk: false,
		},
		{
			name: "path equals the interface",
			line: "SKYGATE_MTU_DETAIL iface=eth0 ifmtu=1500 pmtu6=1500 probing=0",
			want: MTUEvidence{Iface: "eth0", IFMTU: 1500, PMTU6: 1500, Probing: "0"},
			risk: false,
		},
		{
			name: "nothing measured",
			line: "",
			want: MTUEvidence{Probing: "?"},
			risk: false,
		},
		{
			name: "unreadable numbers stay zero",
			line: "SKYGATE_MTU_DETAIL iface=none ifmtu=0 pmtu6=0 probing=? clamp4=0 clamp6=0",
			want: MTUEvidence{Iface: "none", Probing: "?"},
			risk: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseMTUEvidence(c.line)
			if got.Iface != c.want.Iface || got.IFMTU != c.want.IFMTU || got.PMTU6 != c.want.PMTU6 ||
				got.Probing != c.want.Probing || got.Clamp4 != c.want.Clamp4 || got.Clamp6 != c.want.Clamp6 {
				t.Fatalf("ParseMTUEvidence = %+v, want %+v", got, c.want)
			}
			if got.BlackHoleRisk() != c.risk {
				t.Errorf("BlackHoleRisk = %v, want %v", got.BlackHoleRisk(), c.risk)
			}
		})
	}
}

// TestB547_ProbeCommandShape — the command must measure every fact and must stay read-only.
// It also pins the quoting rule that bit the first draft: inside a `sh -c '…'` wrapper a
// nested single quote ends the script, so `awk '{print $5}'` would have silently become a
// broken command (the class of bug that reads as «the probe returned nothing»).
func TestB547_ProbeCommandShape(t *testing.T) {
	for _, want := range []string{
		"SKYGATE_MTU_DETAIL",
		"/sys/class/net/$ifc/mtu",
		"net.ipv4.tcp_mtu_probing",
		"ip -6 route get",
		"TCPMSS",
		"clamp4=",
		"clamp6=",
	} {
		if !strings.Contains(MTUProbeCommand, want) {
			t.Errorf("the MTU probe does not measure %q", want)
		}
	}
	if n := strings.Count(MTUProbeCommand, "'"); n != 2 {
		t.Errorf("the probe contains %d single quotes, want exactly the 2 of its sh -c wrapper (a nested quote truncates the remote script)", n)
	}
	for _, forbidden := range []string{"-A POSTROUTING", "-I POSTROUTING", "sysctl -w", "ip link set"} {
		if strings.Contains(MTUProbeCommand, forbidden) {
			t.Errorf("the probe MUTATES the relay (%q) — it must stay read-only", forbidden)
		}
	}
}

func TestB547_EvidenceKeyIsShared(t *testing.T) {
	if got := MTUEvidenceKey(" Emilia "); got != "exit.mtu_probe.emilia" {
		t.Errorf("MTUEvidenceKey = %q", got)
	}
}
