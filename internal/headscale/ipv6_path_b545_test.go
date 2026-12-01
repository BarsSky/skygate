// ipv6_path_b545_test.go — B545 (2026-12-01)
//
// The operator's report: «три из четырёх exit node degraded, но они в сети и передают
// данные». Measured on the real relays with the exact B544 probe: three of them answered
// SKYGATE_UPLINK_V6=no reason=nonat66 while `ip6tables -t nat` showed a MASQUERADE rule
// with live counters — one chain deeper, in Tailscale's own `ts-postrouting`:
//
//	-P POSTROUTING ACCEPT
//	-A POSTROUTING -j ts-postrouting
//	-A ts-postrouting -m mark --mark 0x40000/0xff0000 -j MASQUERADE
//
// So B544's `nat` piece asked the wrong question: it grepped the DIRECT rules of
// POSTROUTING and read «нет правила» as «нет NAT66». The relay was translating v6 traffic
// (194K packets / 23 MB on the busiest relay) while the page called it broken.
//
// These tests pin the corrected judgement: a rule counts only if (a) POSTROUTING can reach
// its chain and (b) its source can cover the tailnet ULA the client's packet carries.
package headscale

import (
	"strings"
	"testing"
)

// chainedSNAT is the live shape: the rule lives in ts-postrouting, one jump deeper.
const chainedSNAT = "SKYGATE_UPLINK_V6_NAT6=-A ts-postrouting -m mark --mark 0x40000/0xff0000 -j MASQUERADE"

// jumpToTS is the line that makes the chain reachable.
const jumpToTS = "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -j ts-postrouting"

func detailLine(addr, route, fwd, nat, fw6, dial string) string {
	return "SKYGATE_UPLINK_V6_DETAIL addr=" + addr + " route=" + route + " fwd=" + fwd +
		" nat=" + nat + " fw6=" + fw6 + " dial=" + dial
}

// TestB545_ChainedSNATIsRealNAT66 — the exact live case. Every other piece passes, the
// shell could not see NAT66 in POSTROUTING, and the relay is in fact translating.
func TestB545_ChainedSNATIsRealNAT66(t *testing.T) {
	out := strings.Join([]string{
		chainedSNAT,
		jumpToTS,
		detailLine("1", "1", "1", "0", "1", "1"),
		"SKYGATE_UPLINK_V6=no reason=nonat66",
	}, "\n")
	ev := ParseUplinkEvidence(out)
	if ev.Verdict != UplinkYes {
		t.Fatalf("verdict = %q (reason %q), want yes — the relay DOES translate the tailnet source", ev.Verdict, ev.Reason)
	}
	if ev.Pieces[PathNAT66] != 1 {
		t.Errorf("nat piece = %d, want 1", ev.Pieces[PathNAT66])
	}
	if ev.Reason != "" {
		t.Errorf("reason = %q, want empty", ev.Reason)
	}
	if len(ev.NAT6Rules) != 2 {
		t.Errorf("NAT6Rules = %d, want 2 (both reported lines)", len(ev.NAT6Rules))
	}
}

// TestB545_UnreachableRuleDoesNotCount — a MASQUERADE in a chain POSTROUTING never jumps
// to translates nothing. Without this half, «there is a rule somewhere» would be a blanket
// green light.
func TestB545_UnreachableRuleDoesNotCount(t *testing.T) {
	out := strings.Join([]string{
		"SKYGATE_UPLINK_V6_NAT6=-A orphan -s fd7a:115c:a1e0::/48 -j MASQUERADE",
		detailLine("1", "1", "1", "0", "1", "1"),
		"SKYGATE_UPLINK_V6=no reason=nonat66",
	}, "\n")
	ev := ParseUplinkEvidence(out)
	if ev.Verdict != UplinkNo || ev.Reason != "nonat66" {
		t.Fatalf("verdict = %q/%q, want no/nonat66 — an unreachable rule is not NAT66", ev.Verdict, ev.Reason)
	}
}

// TestB545_SourceRangeDecides — the client's packet carries the tailnet ULA. A rule that
// translates some other range cannot rescue it.
func TestB545_SourceRangeDecides(t *testing.T) {
	cases := []struct {
		name string
		rule string
		want UplinkVerdict
	}{
		{
			name: "no source restriction covers everything",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -j MASQUERADE",
			want: UplinkYes,
		},
		{
			name: "the operator's explicit tailnet rule",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -s fd7a:115c:a1e0::/48 -o eth0 -j MASQUERADE",
			want: UplinkYes,
		},
		{
			name: "a wider prefix that still contains the tailnet",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -s fd7a:115c:a1e0::/32 -j SNAT --to-source 2001:db8::1",
			want: UplinkYes,
		},
		{
			name: "another range only",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -s 2001:db8:cafe::/48 -j MASQUERADE",
			want: UplinkNo,
		},
		{
			name: "everything EXCEPT the tailnet",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING ! -s fd7a:115c:a1e0::/48 -j MASQUERADE",
			want: UplinkNo,
		},
		{
			name: "the older negated spelling",
			rule: "SKYGATE_UPLINK_V6_NAT6=-A POSTROUTING -s ! fd7a:115c:a1e0::/48 -j MASQUERADE",
			want: UplinkNo,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := strings.Join([]string{
				c.rule,
				detailLine("1", "1", "1", "0", "1", "1"),
				"SKYGATE_UPLINK_V6=no reason=nonat66",
			}, "\n")
			ev := ParseUplinkEvidence(out)
			if ev.Verdict != c.want {
				t.Fatalf("verdict = %q (reason %q), want %q", ev.Verdict, ev.Reason, c.want)
			}
		})
	}
}

// TestB545_MissingMarkersDoNotAccuse — if the NAT6 lines never arrived (truncated read, a
// noisy login banner) the shell's own answer stands. «We could not read the rules» must not
// turn into «there is no NAT66» — the same rule B538 applies to the whole probe.
func TestB545_MissingMarkersDoNotAccuse(t *testing.T) {
	out := strings.Join([]string{
		detailLine("1", "1", "1", "1", "1", "1"),
		"SKYGATE_UPLINK_V6=yes",
	}, "\n")
	ev := ParseUplinkEvidence(out)
	if ev.Verdict != UplinkYes {
		t.Fatalf("verdict = %q (reason %q), want yes — an absent rule list is not evidence of absence", ev.Verdict, ev.Reason)
	}
	if len(ev.NAT6Rules) != 0 {
		t.Errorf("NAT6Rules = %v, want empty", ev.NAT6Rules)
	}
}

// TestB545_DialRetryIsInTheCommand — one 4-second attempt at a bare-IP HTTPS endpoint gave
// a transient `nodial` on a relay whose next three attempts succeeded. The probe must try
// again before accusing the host.
//
// B546 widened the retry into a set of INDEPENDENT v6 networks: measured live on emilia, a
// ~2-minute window failed every attempt at two targets (11 samples) while other networks
// answered, and minutes later all targets were 5/5. One provider's routing must not decide
// whether a relay is healthy.
func TestB545_DialRetryIsInTheCommand(t *testing.T) {
	for _, want := range []string{
		"ip6tables -t nat -S 2>/dev/null",
		"SKYGATE_UPLINK_V6_NAT6=",
		"for u in",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
		"ipv6.google.com",
	} {
		if !strings.Contains(ClientPathProbeCommand, want) {
			t.Errorf("the probe does not contain %q", want)
		}
	}
	// Still read-only: no rule is installed by the probe.
	for _, forbidden := range []string{"-A POSTROUTING", "-I POSTROUTING", "sysctl -w"} {
		if strings.Contains(ClientPathProbeCommand, forbidden) {
			t.Errorf("the probe MUTATES the relay (%q)", forbidden)
		}
	}
}

// TestB545_OldAnswerFormatStillWorks — a relay whose sshd prints the B538-era answer must
// keep working, and a definite NO must still withdraw ::/0.
func TestB545_OldAnswerFormatStillWorks(t *testing.T) {
	if got := ParseUplinkProbe("SKYGATE_UPLINK_V6=yes"); got != UplinkYes {
		t.Errorf("old yes → %q", got)
	}
	if got := ParseUplinkProbe("SKYGATE_UPLINK_V6=no"); got != UplinkNo {
		t.Errorf("old no → %q", got)
	}
	if got := ParseUplinkProbe(""); got != UplinkUnknown {
		t.Errorf("empty → %q, want unknown", got)
	}
}
