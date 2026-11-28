// route_args_b538_test.go — B538 (2026-11-28): a relay without a working IPv6
// uplink must not advertise `::/0`.
//
// LIVE CASE this pins: the phone `s24-fe--ned` on 5G used the relay `aisha` as its
// exit node. `aisha` has no global IPv6 and no v6 default route, but it advertised
// `::/0` (headscale approved it), so the client's IPv6 entered the tunnel and was
// dropped there — `Ip6OutNoRoutes` 36 627. Instagram/Meta is v6-first, so the
// operator saw «YouTube и Telegram работают, Instagram — нет» through the same
// relay, and the second phone (`skybars-1`, not on a v6 network) was fine.
package headscale

import (
	"strings"
	"testing"
)

func TestBuildTailscaleSetRoutes_V4OnlyRelayDoesNotAdvertiseV6Base_B538(t *testing.T) {
	got := BuildTailscaleSetRoutes([]string{"104.16.0.0/12"}, false)
	if got != "0.0.0.0/0,104.16.0.0/12" {
		t.Fatalf("v4-only relay: got %q, want %q (no ::/0 — it would black-hole every client's IPv6)", got, "0.0.0.0/0,104.16.0.0/12")
	}
	if strings.Contains(got, ExitV6BaseRoute) {
		t.Fatalf("v4-only relay advertisements must not contain %q, got %q", ExitV6BaseRoute, got)
	}
}

func TestBuildTailscaleSetRoutes_CallerSuppliedV6BaseIsDroppedOnV4Only_B538(t *testing.T) {
	// The caller's list is a prefix WISH; the base pair is the builder's decision.
	// A leftover "::/0" in prefix_owner/owned-routes must not resurrect the v6
	// default on a relay that cannot route it.
	got := BuildTailscaleSetRoutes([]string{"::/0", "104.16.0.0/12"}, false)
	if strings.Contains(got, ExitV6BaseRoute) {
		t.Fatalf("a caller-supplied ::/0 must be dropped on a v4-only relay, got %q", got)
	}
}

func TestBuildTailscaleSetRoutes_IPv6RelayKeepsBothBases_B538(t *testing.T) {
	got := BuildTailscaleSetRoutes([]string{"104.16.0.0/12"}, true)
	if got != "0.0.0.0/0,::/0,104.16.0.0/12" {
		t.Fatalf("v6-capable relay: got %q, want the full base pair first", got)
	}
}

func TestBuildTailscaleSetCommand_V4OnlyOmitsV6Base_B538(t *testing.T) {
	got := BuildTailscaleSetCommand([]string{"10.0.0.0/8"}, 1, false)
	if strings.Contains(got, "::/0") {
		t.Fatalf("v4-only command must not carry ::/0: %q", got)
	}
	if !strings.Contains(got, "--advertise-routes=0.0.0.0/0,10.0.0.0/8") {
		t.Fatalf("v4-only command lost the v4 base or the prefix: %q", got)
	}
	if !strings.Contains(got, "--accept-routes=true") {
		t.Fatalf("the accept-routes flag must survive: %q", got)
	}
}

// TestExpectedAdvertisedRoutes_AgreesWithBuilder_B538 is the invariant B451 depends
// on: the read-back verification compares the node's prefs against
// ExpectedAdvertisedRoutes, so the expected set MUST be exactly what the builder put
// on the command line — for BOTH verdicts. A mismatch here invents a verification
// failure on a correct apply (the class of self-inflicted red B451 exists to stop).
func TestExpectedAdvertisedRoutes_AgreesWithBuilder_B538(t *testing.T) {
	prefixes := []string{"104.16.0.0/12", "::/0", "10.0.0.0/8", "10.0.0.0/8"}
	for _, hasIPv6 := range []bool{true, false} {
		built := strings.Split(BuildTailscaleSetRoutes(prefixes, hasIPv6), ",")
		if got, want := ExpectedAdvertisedRoutes(prefixes, hasIPv6), NormalizeRouteSet(built); !equalStrings(got, want) {
			t.Fatalf("hasIPv6=%v: ExpectedAdvertisedRoutes = %v, builder produced %v", hasIPv6, got, want)
		}
	}
}

func TestExpectedAdvertisedRoutes_V4OnlyHasNoV6Base_B538(t *testing.T) {
	got := ExpectedAdvertisedRoutes([]string{"10.0.0.0/8"}, false)
	for _, r := range got {
		if r == ExitV6BaseRoute {
			t.Fatalf("v4-only expected set must not expect ::/0: %v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("want exactly 0.0.0.0/0 + the prefix, got %v", got)
	}
}

func TestParseUplinkProbe_B538(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want UplinkVerdict
	}{
		{"yes", "SKYGATE_UPLINK_V6=yes\n", UplinkYes},
		{"no", "SKYGATE_UPLINK_V6=no\n", UplinkNo},
		{"banner then yes", "Welcome to Ubuntu 24.04\n\nSKYGATE_UPLINK_V6=yes\n", UplinkYes},
		{"banner then no", "Last login: Mon Nov 28\nSKYGATE_UPLINK_V6=no", UplinkNo},
		// An unreadable answer is NOT "no": an ssh banner, a permission error or
		// empty output says nothing about the host's uplink.
		{"empty", "", UplinkUnknown},
		{"unrelated output", "Permission denied (publickey).\n", UplinkUnknown},
		{"malformed marker", "SKYGATE_UPLINK_V6=maybe\n", UplinkUnknown},
	}
	for _, c := range cases {
		if got := ParseUplinkProbe(c.in); got != c.want {
			t.Errorf("%s: ParseUplinkProbe(%q) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
}

// TestUplinkVerdict_UnknownKeepsPreviousBehaviour_B538 pins the safe default: the
// bug being fixed is an OVER-advertisement, but stripping a WORKING relay's v6
// default because the probe could not be read would be a new outage. Unknown must
// therefore behave like "has IPv6".
func TestUplinkVerdict_UnknownKeepsPreviousBehaviour_B538(t *testing.T) {
	if !UplinkUnknown.HasIPv6() {
		t.Error("UplinkUnknown.HasIPv6() = false — an unreadable probe must not change what the relay advertises")
	}
	if !UplinkYes.HasIPv6() {
		t.Error("UplinkYes.HasIPv6() = false")
	}
	if UplinkNo.HasIPv6() {
		t.Error("UplinkNo.HasIPv6() = true — a v4-only relay would advertise ::/0 and black-hole clients")
	}
	if got := UplinkUnknown.String(); got != "unknown" {
		t.Errorf("UplinkUnknown.String() = %q", got)
	}
}

func TestUplinkProbeCommand_ExcludesTailscaleInterface_B538(t *testing.T) {
	// Every tailnet node carries an fd7a:… ULA on tailscale0, so a probe that
	// counted it would answer "yes" on this very v4-only relay.
	for _, want := range []string{"ip -6 route show default", "scope global", "tailscale0", UplinkProbeMarker} {
		if !strings.Contains(UplinkProbeCommand, want) {
			t.Errorf("UplinkProbeCommand must mention %q: %s", want, UplinkProbeCommand)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
