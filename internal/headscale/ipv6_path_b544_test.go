// ipv6_path_b544_test.go — B544 (2026-11-30)
//
// B538 asked «есть ли у релея IPv6» and withheld `::/0` on a definite NO. The operator's
// next report — Instagram hanging on 4G even on relays with a global v6 address — shows
// why that is necessary but not sufficient: a Tailscale client's packet arrives at the
// exit node with a TAILNET source (fd7a:…), so it needs forwarding, NAT66 and an ACCEPT
// in the ip6tables FORWARD chain before it can leave. `provision_b412` installed NAT for
// IPv4 ONLY, and every check skygate had said "the relay has IPv6".
//
// These tests pin the CLIENT-path probe: one verdict per missing piece, `yes` only when
// all of them answered, and `unknown` (which never withdraws `::/0`) when the probe could
// not run or curl is absent.
package headscale

import (
	"strings"
	"testing"
)

func TestB544_ParseEvidencePerPiece(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		wantV      UplinkVerdict
		wantReason string
		wantMiss   []string
	}{
		{
			name:  "the full path",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=1\nSKYGATE_UPLINK_V6=yes",
			wantV: UplinkYes,
		},
		{
			name:  "the operator's case: address and route, no NAT66",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=0 fw6=1 dial=1\nSKYGATE_UPLINK_V6=no reason=nonat66",
			wantV: UplinkNo, wantReason: "nonat66", wantMiss: []string{"nat"},
		},
		{
			name:  "forwarding off",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=0 nat=1 fw6=1 dial=1\nSKYGATE_UPLINK_V6=no reason=noforwarding",
			wantV: UplinkNo, wantReason: "noforwarding", wantMiss: []string{"fwd"},
		},
		{
			name:  "address and route present, the dial fails",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=0\nSKYGATE_UPLINK_V6=no reason=nodial",
			wantV: UplinkNo, wantReason: "nodial", wantMiss: []string{"dial"},
		},
		{
			name:  "curl absent — not measured, not an accusation",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=2\nSKYGATE_UPLINK_V6=unknown",
			wantV: UplinkUnknown,
		},
		{
			name:  "a v4-only relay",
			out:   "SKYGATE_UPLINK_V6_DETAIL addr=0 route=0 fwd=0 nat=0 fw6=0 dial=2\nSKYGATE_UPLINK_V6=no reason=noaddr",
			wantV: UplinkNo, wantReason: "noaddr", wantMiss: []string{"addr", "route", "fwd", "nat", "fw6"},
		},
		{
			name:  "an unreadable answer",
			out:   "ssh: connect to host 192.0.2.9 port 22: Connection timed out",
			wantV: UplinkUnknown,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev := ParseUplinkEvidence(c.out)
			if ev.Verdict != c.wantV {
				t.Fatalf("verdict = %q, want %q", ev.Verdict, c.wantV)
			}
			if ev.Reason != c.wantReason {
				t.Errorf("reason = %q, want %q", ev.Reason, c.wantReason)
			}
			if got := ev.Missing(); strings.Join(got, ",") != strings.Join(c.wantMiss, ",") {
				t.Errorf("missing = %v, want %v", got, c.wantMiss)
			}
		})
	}
}

// TestB544_UnknownNeverWithdrawsTheRoute is the B538 safety rule, restated for the new
// probe: only a measured NO may take `::/0` away.
func TestB544_UnknownNeverWithdrawsTheRoute(t *testing.T) {
	for _, out := range []string{
		"",
		"ssh: Permission denied (publickey).",
		"SKYGATE_UPLINK_V6=unknown",
	} {
		ev := ParseUplinkEvidence(out)
		if ev.Verdict.HasIPv6() != true {
			t.Errorf("a probe answer %q withdrew ::/0 — an unreadable answer must not change what the relay advertises", out)
		}
	}
	// And a definite NO does take it away, in both the old and the new format.
	for _, out := range []string{
		"SKYGATE_UPLINK_V6=no",
		"SKYGATE_UPLINK_V6=no reason=nonat66",
	} {
		if ParseUplinkEvidence(out).Verdict.HasIPv6() {
			t.Errorf("%q did not withdraw ::/0 — a measured no must", out)
		}
		// B538's parser must keep understanding both.
		if ParseUplinkProbe(out) != UplinkNo {
			t.Errorf("ParseUplinkProbe(%q) lost the B538 behaviour", out)
		}
	}
}

// TestB544_ProbeCommandAsksEveryPiece — a parser without a producer is a check that cannot
// fail. The command must gather each fact and must be read-only.
func TestB544_ProbeCommandAsksEveryPiece(t *testing.T) {
	for _, want := range []string{
		"net.ipv6.conf.all.forwarding",
		// B545 renegotiated this assertion: the nat table is now read WHOLE and judged in
		// Go (chain reachability + source range), because grep-ing the direct rules of
		// POSTROUTING reported «нет NAT66» on three relays that were translating real
		// traffic through Tailscale's chained ts-postrouting rule. The piece is still
		// asked for — its answer is just not a one-line grep any more.
		"ip6tables -t nat -S 2>/dev/null",
		"SKYGATE_UPLINK_V6_NAT6=",
		"ip6tables -S FORWARD",
		"curl -6",
		"SKYGATE_UPLINK_V6_DETAIL",
		"SKYGATE_UPLINK_V6=no reason=",
	} {
		if !strings.Contains(ClientPathProbeCommand, want) {
			t.Errorf("the probe does not gather %q", want)
		}
	}
	for _, forbidden := range []string{"-A POSTROUTING", "-I POSTROUTING", "sysctl -w", "iptables -A"} {
		if strings.Contains(ClientPathProbeCommand, forbidden) {
			t.Errorf("the probe MUTATES the relay (%q) — it must be read-only", forbidden)
		}
	}
}

// TestB544_DescribeAlwaysNamesTheReason — the journal line must carry the missing piece.
func TestB544_DescribeAlwaysNamesTheReason(t *testing.T) {
	if got := (UplinkEvidence{Verdict: UplinkNo, Reason: "nonat66"}).Describe(); !strings.Contains(got, "nonat66") {
		t.Errorf("Describe() = %q, want the reason", got)
	}
	if got := (UplinkEvidence{Verdict: UplinkYes}).Describe(); got != "yes" {
		t.Errorf("Describe() on a healthy path = %q, want \"yes\"", got)
	}
}
