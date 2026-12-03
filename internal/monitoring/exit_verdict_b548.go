// exit_verdict_b548.go — B548 (2026-12-02)
//
// THE OPERATOR'S CORRECTION: «Зачем убирать emilia у телефонов в приложении — это неверное
// решение, узел работал и надо было решить ситуацию что он постоянно скачет для skygate, а ты
// предлагаешь убрать». He is right, and both defects this file fixes are about skygate's OPINION
// of a working relay.
//
// 1. THE PROBE JUDGED THE RELAY'S OWN APPLICATION TRAFFIC. Its `dial` piece was
// `curl -6 https://<target>/` exiting 0 — DNS+TCP+TLS+HTTP as the RELAY ITSELF. But a relay does
// not proxy anything: it FORWARDS packets, and the client's TLS runs end-to-end with the
// destination. So a relay whose own ClientHello cannot cross its own provider path (emilia: path
// MTU 1456 vs interface 1500, `tcp_mtu_probing=0`) is still a perfect exit node for a client
// whose tunnel MTU is 1280. B548 made `dial` the TCP CONNECT alone and moved the handshake to an
// INFORMATIONAL `tls` piece (see ipv6_path_b544.go).
//
// 2. ONE SAMPLE (OR TWO) STILL DECIDED A HEALTH VERDICT. B546 taught the sampler that a lone NO
// is a sample, two in a row are a measurement — and the row kept alternating, because the
// underlying fact is a BURSTY uplink. Measured live on emilia, eight rounds of one probe each:
// the first four failed at the TCP level on all three targets (`time_connect=0.000000`), the
// next four answered 301/302/200 in 26–50 ms. A 5-minute tick samples such a truth at random, so
// «two in a row» is reached routinely.
//
// WHAT A HEALTH VERDICT IS ACTUALLY ASKED. Not «is v6 available at this instant» — a bursty
// uplink is not a broken one — but «has this relay been unable to carry v6 for so long that
// calling it degraded is the useful description». So the confirmation is a WINDOW: the monitor
// keeps the last V6SampleWindow samples (one character each, oldest first) and
//
//	degrade — a run of NO samples at the end of the window, of the length the case deserves:
//	          V6StaticRun when the relay has no IPv6 ADDRESS or no v6 ROUTE (a static fact:
//	          nothing can leave such a host, whatever the uplink does, so 10 minutes are enough),
//	          otherwise the whole window (one hour of continuous absence, because a bursty
//	          uplink that fails most of the time still fails INTERMITTENTLY — measured live on
//	          emilia: 149 of 240 dials failed, i.e. 62%, in bursts — and a shorter threshold
//	          makes the row flip several times an hour, which is what the operator reported);
//	restore — any YES inside the window: v6 DOES work through this relay, so a bursty uplink
//	          stays `online`, where it belongs, and the burst remains visible in the evidence;
//	otherwise — the stored verdict stands (nothing new was learned).
//
// The window lives in global_settings (`exit.v6_samples.<host>`) because it must survive a
// restart and be readable by a human debugging the row. An UNMEASURED sample (probe error, no
// curl, no route) is never appended: «не смогли спросить» must not move a window any more than
// it may withdraw `::/0` (B538's rule).
package monitoring

import (
	"strconv"
	"strings"

	"skygate/internal/headscale"
)

const (
	// V6SampleWindow is how many samples the window holds: 12 × the monitor's 5-minute tick =
	// one hour. A relay whose ADDRESS and ROUTE are present is degraded only when the whole
	// hour failed, because a partially working uplink (emilia: 62% of dials failed, in bursts)
	// fails intermittently by definition — B546 shipped «two in a row» and this block first
	// shipped «six in a row» (30 minutes), both of which a 62% failure rate reaches routinely.
	V6SampleWindow = 12
	// V6StaticRun is the run that confirms a degradation when the relay reports a STATIC
	// absence — no global IPv6 address, or no v6 default route. That is not availability, it is
	// a capability: nothing can leave such a host until the operator fixes it, so waiting an
	// hour to say so would only delay the honest answer (and the `::/0` withhold that protects
	// the clients). Two samples, not one, so a single unreadable probe cannot do it.
	V6StaticRun = 2
)

// V6SamplesKey is the global_settings key holding one relay's sample window. Shared by the
// writer (the monitor) and by anybody reading it while debugging, so the two cannot disagree
// about where the history lives.
func V6SamplesKey(host string) string {
	return "exit.v6_samples." + strings.ToLower(strings.TrimSpace(host))
}

// recordV6Sample appends ONE measured sample to the window. An unmeasured sample is not a
// sample: it returns the history unchanged, so a probe that could not ask never counts as a
// failure (and never as a success either).
func recordV6Sample(history string, sample headscale.UplinkVerdict) string {
	var c string
	switch sample {
	case headscale.UplinkYes:
		c = "y"
	case headscale.UplinkNo:
		c = "n"
	default:
		return history
	}
	history = sanitizeV6History(history) + c
	if len(history) > V6SampleWindow {
		history = history[len(history)-V6SampleWindow:]
	}
	return history
}

// sanitizeV6History keeps only the characters the window means, so a hand-edited or truncated
// value cannot be read as a run of failures.
func sanitizeV6History(history string) string {
	var b strings.Builder
	for _, r := range history {
		if r == 'y' || r == 'n' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > V6SampleWindow {
		out = out[len(out)-V6SampleWindow:]
	}
	return out
}

// confirmedUplink is the ONE decision: what the column should say, given this tick's sample, the
// window (which already contains that sample), the stored confirmed verdict, and how long a run of
// NO samples this case deserves (V6StaticRun or V6SampleWindow).
//
// The ORDER matters. A single YES outranks the run test: «v6 worked through this relay within the
// window» is the fact the operator cares about, and a burst that ends must restore the relay
// immediately — holding recovery back would make the page flap in the other direction. Only a run
// of NOs that fills the case's threshold is an accusation.
func confirmedUplink(sample headscale.UplinkVerdict, history string, stored headscale.UplinkVerdict, requiredRun int) headscale.UplinkVerdict {
	if sample == headscale.UplinkUnknown {
		return stored
	}
	history = sanitizeV6History(history)
	if len(history) == 0 || requiredRun <= 0 {
		return stored
	}
	if strings.Contains(history, "y") {
		return headscale.UplinkYes
	}
	if len(history) >= requiredRun {
		return headscale.UplinkNo
	}
	return stored
}

// describeV6Window is the journal/evidence sentence for a sample: how many of the window's
// samples answered and how long the current silence is. It is deliberately additive — a line that
// only said «held» would leave the operator unable to see the burst that caused it.
func describeV6Window(history string, requiredRun int) string {
	history = sanitizeV6History(history)
	if history == "" {
		return "no samples yet"
	}
	run := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i] != 'n' {
			break
		}
		run++
	}
	return "last " + strconv.Itoa(len(history)) + " samples: " + strconv.Itoa(strings.Count(history, "y")) +
		" yes, " + strconv.Itoa(strings.Count(history, "n")) + " no (NO run " + strconv.Itoa(run) + "/" + strconv.Itoa(requiredRun) + ")"
}

// pathPieceOK reports whether a probe piece was MEASURED as ok (1). An absent key is not ok: an
// older probe that did not answer the piece must not be read as «this host has no address»,
// because that would take the fast path on a guess — the same rule that keeps an unreadable
// probe out of the window entirely.
func pathPieceOK(pieces map[headscale.IPv6PathCheck]int, piece headscale.IPv6PathCheck) bool {
	v, ok := pieces[piece]
	return ok && v == 1
}
