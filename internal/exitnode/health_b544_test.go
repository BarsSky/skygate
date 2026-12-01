// health_b544_test.go — B544 (2026-11-30)
//
// The v4 health probe could say "no MASQUERADE → clients cannot leave" and be right.
// For IPv6 the same shape of answer was missing entirely: a relay could pass every check
// skygate had (global v6 address, default route, v4 NAT) and still carry NOTHING over v6,
// because the tailnet ULA source needs NAT66 and the FORWARD chain needs an ACCEPT for
// ip6tables. That is the «Instagram hangs on 4G» mechanism.
package exitnode

import (
	"strings"
	"testing"
)

// TestB544_ParseHealthReadsTheV6Facts — the parser must accept the new keys and stay
// compatible with an older relay that prints only v4 facts.
func TestB544_ParseHealthReadsTheV6Facts(t *testing.T) {
	out := strings.Join([]string{
		"ip_forward=1",
		"masq=1",
		"forward=2",
		"ip6_forward=1",
		"masq6=0",
		"forward6=1",
		"tailscale=up",
		"HEALTH_DONE=1",
	}, "\n")
	h := ParseHealth(out)
	if h.IPForward6 != "1" || h.Masq6 != 0 || h.Forward6 != 1 {
		t.Fatalf("v6 facts = (%q,%d,%d), want (\"1\",0,1)", h.IPForward6, h.Masq6, h.Forward6)
	}
	if !h.TailscaleUp {
		t.Error("tailscale=up was not read")
	}

	// An OLDER probe (v4 keys only) must not look like a v6 failure: the fields stay
	// "absent", which the verdict treats as «not measured», not as «broken».
	old := ParseHealth("ip_forward=1\nmasq=1\nforward=2\ntailscale=up\n")
	if old.Masq6 != -1 || old.IPForward6 != "?" {
		t.Fatalf("an old probe reported v6 facts it never printed: %+v", old)
	}
	if v := HealthVerdict(old); v != "" {
		t.Errorf("an old probe produced a verdict %q — «not measured» must never read as «broken»", v)
	}
}

// TestB544_HealthVerdictNamesNAT66 — the operator's case: v4 fine, v6 address present,
// NAT66 missing. The verdict must name it, and it must NOT distract with v4 advice.
func TestB544_HealthVerdictNamesNAT66(t *testing.T) {
	h := Health{
		IPForward: "1", Masq: 1, Forward: 2, TailscaleUp: true,
		IPForward6: "1", Masq6: 0, Forward6: 1, HasV6Addr: true,
	}
	v := HealthVerdict(h)
	if !strings.Contains(strings.ToLower(v), "nat66") && !strings.Contains(v, "ip6tables") {
		t.Fatalf("verdict = %q, want a sentence naming NAT66/ip6tables", v)
	}
	if strings.Contains(v, "MASQUERADE в nat/POSTROUTING — клиенты не выйдут") {
		t.Error("the v4 remedy was reported although v4 NAT is present")
	}
}

// TestB544_HealthVerdictIgnoresV6OnAV4OnlyRelay — a relay with no v6 uplink is legal
// (B538 just withholds ::/0). It must not be reported as broken for lacking NAT66.
func TestB544_HealthVerdictIgnoresV6OnAV4OnlyRelay(t *testing.T) {
	h := Health{
		IPForward: "1", Masq: 1, Forward: 2, TailscaleUp: true,
		IPForward6: "1", Masq6: 0, Forward6: 0, HasV6Addr: false,
	}
	if v := HealthVerdict(h); v != "" {
		t.Errorf("verdict = %q, want empty: a v4-only relay is legal and must not be accused", v)
	}
}

// TestB544_HealthScriptAsksTheV6Questions — the script must actually print the keys the
// parser reads (a parser without a producer is a check that cannot fail).
func TestB544_HealthScriptAsksTheV6Questions(t *testing.T) {
	s := BuildHealthScript()
	for _, want := range []string{"ip6_forward=", "masq6=", "forward6=", "ip6tables", "v6_addr="} {
		if !strings.Contains(s, want) {
			t.Errorf("HealthScript does not ask for %q", want)
		}
	}
	if strings.Contains(s, "ip6tables -A ") || strings.Contains(s, "iptables -A ") {
		t.Error("the health script MUTATES firewall state — it must be read-only by design (B417.1)")
	}
}

// TestB544_ProvisioningAddsNAT66 — the provisioning script must carry idempotent v6 NAT
// rules, guarded by an actual v6 uplink, and must verify v6 forwarding instead of
// writing it into a file with `|| true`.
func TestB544_ProvisioningAddsNAT66(t *testing.T) {
	r := &Request{Host: "203.0.113.10", User: "root", NodeName: "relay1", SetupNAT: true}
	script := BuildProvisionScript(*r, "testkey")
	for _, want := range []string{
		"ip6tables -t nat -C POSTROUTING -s '" + DefaultNAT6SourceCIDR + "'",
		"ip6tables -t nat -A POSTROUTING -s '" + DefaultNAT6SourceCIDR + "'",
		"ip6tables -A FORWARD -i tailscale0",
		"net.ipv6.conf.all.forwarding",
		"skipped-no-v6-uplink",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the provisioning script is missing %q — v6 would still die silently", want)
		}
	}
	// -C must come before -A for the v6 rules too (a re-run must not duplicate them).
	check := strings.Index(script, "ip6tables -t nat -C POSTROUTING")
	add := strings.Index(script, "ip6tables -t nat -A POSTROUTING")
	if check < 0 || add < 0 || check > add {
		t.Error("the NAT66 rule is added before it is checked — a re-run would duplicate it")
	}
}
