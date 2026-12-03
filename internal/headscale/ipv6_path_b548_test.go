// ipv6_path_b548_test.go — B548 (2026-12-02)
//
// The operator's report: «почему постоянно скачет emilia с online до degraded?» — and, after
// B546 made the sampler tolerate one bad sample, the same relay still crossed the line every
// few ticks. The stored evidence named the culprit without accusing it:
//
//	addr=1 route=1 fwd=1 nat=1 fw6=1 dial=0        ← emilia, while serving phones
//	path MTU 1456 (interface 1500), tcp_mtu_probing=0
//
// `dial` was `curl -6 https://<target>/` exiting 0 — i.e. a COMPLETE TLS + HTTP exchange on
// the RELAY's own path. A 1500-byte ClientHello is dropped by that path, no ICMPv6
// Packet-Too-Big comes back (tcp_mtu_probing is off), so the handshake stalled for the whole
// timeout and the probe reported «the relay has no IPv6». It did — clients got through,
// because a Tailscale client's packets enter the tunnel at MTU 1280 and never meet the cliff.
//
// THE RULE THESE TESTS PIN: the probe measures the CLIENT path, so `dial` is the TCP connect
// alone, and the handshake it used to require is a separate INFORMATIONAL piece (`tls`) that
// can never move a verdict. B545's lesson applies to the fix as well: the informational piece
// must still be REPORTED — silence would just be a different way of hiding the mechanism.
package headscale

import (
	"strings"
	"testing"
)

// detailWithTLS is the B548 evidence line: the seven pieces, `tls` included.
func detailWithTLS(dial, tls string) string {
	return "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=" + dial + " tls=" + tls
}

// TestB548_HealthyPathWithBrokenRelayTLS — the exact live emilia case. Every client-path
// piece answered YES; only the relay's own handshake failed. The verdict must be yes: a relay
// that forwards clients perfectly is not degraded because its own egress is fragile.
func TestB548_HealthyPathWithBrokenRelayTLS(t *testing.T) {
	out := strings.Join([]string{
		detailWithTLS("1", "0"),
		"SKYGATE_UPLINK_V6=yes",
	}, "\n")
	ev := ParseUplinkEvidence(out)
	if ev.Verdict != UplinkYes {
		t.Fatalf("verdict = %q (reason %q), want yes — the CLIENT path was fine", ev.Verdict, ev.Reason)
	}
	if got := ev.Pieces[PathTLS]; got != 0 {
		t.Errorf("tls piece = %d, want 0 — the relay's own handshake must still be reported", got)
	}
	if missing := ev.Missing(); len(missing) != 0 {
		t.Errorf("Missing() = %v, want empty — the informational piece must never accuse", missing)
	}
	if !strings.Contains(ev.Detail, "tls=0") {
		t.Errorf("Detail = %q, want the tls piece in it (a mechanism nobody reports is a mechanism nobody can fix)", ev.Detail)
	}
}

// TestB548_TLSNeverMovesTheVerdict — the piece is INFORMATIONAL by construction. Parse every
// combination of (dial, tls) and assert that `tls` changes nothing: the ladder reads six
// pieces, and this test fails if someone adds the seventh to it.
func TestB548_TLSNeverMovesTheVerdict(t *testing.T) {
	for _, dial := range []string{"0", "1", "2"} {
		for _, tls := range []string{"0", "1", "2"} {
			out := strings.Join([]string{
				detailWithTLS(dial, tls),
				// A deliberately WRONG verdict line: reconcileNAT6() recomputes from the
				// pieces, so the test sees the ladder's own answer, not the shell's copy.
				"SKYGATE_UPLINK_V6=yes",
			}, "\n")
			ev := ParseUplinkEvidence(out)
			want, wantReason := UplinkYes, ""
			switch dial {
			case "0":
				want, wantReason = UplinkNo, "nodial"
			case "2":
				want = UplinkUnknown
			}
			if ev.Verdict != want || ev.Reason != wantReason {
				t.Errorf("dial=%s tls=%s → %q/%q, want %q/%q — tls must not decide the verdict",
					dial, tls, ev.Verdict, ev.Reason, want, wantReason)
			}
		}
	}
}

// TestB548_OldEvidenceWithoutTLSStillReads — the evidence lines already in global_settings
// (written by v1.5.298 and earlier) have no `tls` key. They must parse exactly as before: an
// absent key is «not measured», never «failed».
func TestB548_OldEvidenceWithoutTLSStillReads(t *testing.T) {
	out := strings.Join([]string{
		detailLine("1", "1", "1", "1", "1", "1"),
		"SKYGATE_UPLINK_V6=yes",
	}, "\n")
	ev := ParseUplinkEvidence(out)
	if ev.Verdict != UplinkYes {
		t.Fatalf("verdict = %q, want yes", ev.Verdict)
	}
	if _, ok := ev.Pieces[PathTLS]; ok {
		t.Errorf("tls piece present (%d) on a pre-B548 line — an absent key must stay absent, or the page would claim a measurement nobody took", ev.Pieces[PathTLS])
	}
}

// TestB548_ProbeMeasuresConnectNotHandshake — the producer half. A parser whose producer
// still requires the handshake would keep the old behaviour with new names, so the command's
// SHAPE is pinned: `dial` comes from curl's own connect time, `tls` from the HTTP status.
func TestB548_ProbeMeasuresConnectNotHandshake(t *testing.T) {
	for _, want := range []string{
		// curl reports the connect time itself — the only honest way to say «TCP worked»
		// without depending on the application layer.
		`-w "%{http_code} %{time_connect}"`,
		`conn=${out##* }`,
		`case "$conn" in ""|0.000000) ;; *) dial=1 ;; esac`,
		`case "$code" in 2??|3??) tls=1 ;; esac`,
		// The piece is measured to a definite answer once the path works, so the page can
		// say «the relay's own TLS is fragile» instead of «not measured».
		`if [ "$dial" = "1" ] && [ "$tls" = "2" ]; then tls=0; fi`,
		// …and it is reported.
		"tls=$tls",
	} {
		if !strings.Contains(ClientPathProbeCommand, want) {
			t.Errorf("the probe does not contain %q", want)
		}
	}
	// The old coupling must be GONE: a completed handshake may not be a precondition for
	// the dial piece, which is what made emilia flap.
	if strings.Contains(ClientPathProbeCommand, "&& { dial=1; break; }") {
		t.Errorf("the dial is still set from a completed curl run — the relay's own TLS decides the verdict again")
	}
	if strings.Contains(ClientPathProbeCommand, `dial=1 ;; *) ;;`) {
		t.Errorf("the dial is set from curl's exit status instead of its connect time")
	}
}

// TestB548_NoCurlStaysUnmeasured — the retry loop was rewritten, so re-assert the B538 rule it
// must not lose: with no curl (or no route) nothing was measured, and an unmeasured path never
// withdraws ::/0.
func TestB548_NoCurlStaysUnmeasured(t *testing.T) {
	if got := ParseUplinkEvidence("SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=2 tls=2\nSKYGATE_UPLINK_V6=unknown"); got.Verdict != UplinkUnknown {
		t.Errorf("no curl → %q, want unknown", got.Verdict)
	}
	if got := ParseUplinkEvidence("SKYGATE_UPLINK_V6_DETAIL addr=1 route=0 fwd=1 nat=1 fw6=1 dial=2 tls=2\nSKYGATE_UPLINK_V6=no reason=noroute"); got.Reason != "noroute" {
		t.Errorf("no route → %q/%q, want no/noroute", got.Verdict, got.Reason)
	}
}
