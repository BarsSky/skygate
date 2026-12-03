// exit_verdict_b548_test.go — B548 (2026-12-02)
//
// The operator: «Зачем убирать emilia у телефонов в приложении — это неверное решение, узел
// работал и надо было решить ситуацию что он постоянно скачет для skygate». Two facts made the
// row flap, and both are about skygate's OPINION rather than the relay's work:
//
//  1. The probe required the relay's OWN TLS handshake to complete. A relay only forwards
//     packets — it is not a proxy — so its own application traffic decides nothing for a client.
//     B548's `dial` is the TCP connect, and the handshake became an informational `tls` piece.
//  2. A 5-minute tick sampled a BURSTY uplink at random. Measured live on emilia, eight rounds of
//     one probe each: the first four failed at the TCP level on all three targets
//     (`time_connect=0.000000`), the next four answered 301/302/200 in 26–50 ms. B546's «two in a
//     row» was therefore reached routinely, and the page kept alternating.
//
// The window is the answer (`exit_verdict_b548.go`): a relay is degraded only when every sample of
// the last half hour answered NO, and the first YES restores it. These tests pin the pure
// decision, the storage, the journal, and the state the operator actually sees.
package monitoring

import (
	"bytes"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"skygate/internal/db"
	"skygate/internal/headscale"
)

// b548Detail is the emilia evidence shape: the client path is whole, `tls` may not be.
const b548Detail = "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=1 tls=0"

func b548StubMTU(t *testing.T) {
	t.Helper()
	old := probeMTUFn
	probeMTUFn = func(string, string, string) (headscale.MTUEvidence, error) {
		return headscale.MTUEvidence{}, stubbedProbeError("ssh: not in this test")
	}
	t.Cleanup(func() { probeMTUFn = old })
}

// --- pure: the window ---------------------------------------------------------------

// TestB548_WindowKeepsOrderAndCap — the window is oldest-first and one hour long; a longer
// value must not grow without bound (it lives in global_settings), and garbage must not be read as
// a run of failures.
func TestB548_WindowKeepsOrderAndCap(t *testing.T) {
	h := ""
	for i := 0; i < V6SampleWindow+5; i++ {
		h = recordV6Sample(h, headscale.UplinkYes)
	}
	if len(h) != V6SampleWindow {
		t.Fatalf("window length = %d, want %d", len(h), V6SampleWindow)
	}
	// "xyzn!y" keeps y,n,y — then the new sample is appended.
	if got := recordV6Sample("xyzn!y", headscale.UplinkNo); got != "ynyn" {
		t.Fatalf("garbage history recorded as %q, want \"ynyn\" (only measured samples count)", got)
	}
	if got := recordV6Sample("yyy", headscale.UplinkUnknown); got != "yyy" {
		t.Fatalf("an UNMEASURED sample was appended (%q) — «не смогли спросить» is not a failure", got)
	}
	if got := V6SamplesKey("  Emilia "); got != "exit.v6_samples.emilia" {
		t.Fatalf("V6SamplesKey = %q", got)
	}
}

// TestB548_DecisionIsAWindow — the outcomes, each for its own reason.
func TestB548_DecisionIsAWindow(t *testing.T) {
	const (
		yes = headscale.UplinkYes
		no  = headscale.UplinkNo
		unk = headscale.UplinkUnknown
	)
	cases := []struct {
		name    string
		sample  headscale.UplinkVerdict
		history string
		stored  headscale.UplinkVerdict
		run     int
		want    headscale.UplinkVerdict
	}{
		{
			name:   "one NO does not degrade a working relay",
			sample: no, history: "yyyn", stored: yes, run: V6SampleWindow, want: yes,
		},
		{
			name:   "two NOs do not either — that was B546 and it kept flapping",
			sample: no, history: "yynn", stored: yes, run: V6SampleWindow, want: yes,
		},
		{
			name:   "the whole window of silence is the measurement",
			sample: no, history: "nnnnnnnnnnnn", stored: yes, run: V6SampleWindow, want: no,
		},
		{
			name:   "half the window of silence is not, for an available path",
			sample: no, history: "nnnnnn", stored: yes, run: V6SampleWindow, want: yes,
		},
		{
			name:   "a static absence is confirmed by the short run",
			sample: no, history: "nn", stored: yes, run: V6StaticRun, want: no,
		},
		{
			name:   "but not by a single sample",
			sample: no, history: "n", stored: yes, run: V6StaticRun, want: yes,
		},
		{
			name:   "a window that still holds one YES is not degraded",
			sample: no, history: "ynnnnnnnnnnn", stored: no, run: V6SampleWindow, want: yes,
		},
		{
			name:   "a broken relay stays broken without a YES",
			sample: no, history: "nnnnnnnnnnnn", stored: no, run: V6SampleWindow, want: no,
		},
		{
			name:   "an unmeasured sample never moves the window",
			sample: unk, history: "yyy", stored: yes, run: V6SampleWindow, want: yes,
		},
		{
			name:   "an unmeasured sample cannot upgrade an unknown either",
			sample: unk, history: "", stored: unk, run: V6SampleWindow, want: unk,
		},
		{
			name:   "a relay with no history at all is not judged",
			sample: no, history: "", stored: unk, run: V6StaticRun, want: unk,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := confirmedUplink(c.sample, c.history, c.stored, c.run); got != c.want {
				t.Fatalf("confirmedUplink(sample=%s history=%q stored=%s run=%d) = %s, want %s",
					c.sample, c.history, c.stored, c.run, got, c.want)
			}
		})
	}
}

// TestB548_WindowIsExplainable — the journal line must say how many samples answered and how long
// the current silence is; «held» alone is the silence B545 warned about.
func TestB548_WindowIsExplainable(t *testing.T) {
	got := describeV6Window("yynnnn", V6SampleWindow)
	for _, want := range []string{"6", "2 yes", "4 no", "4/" + strconv.Itoa(V6SampleWindow)} {
		if !strings.Contains(got, want) {
			t.Errorf("describeV6Window(%q) = %q, missing %q", "yynnnn", got, want)
		}
	}
	if got := describeV6Window("", V6SampleWindow); got != "no samples yet" {
		t.Errorf("empty window described as %q", got)
	}
}

// --- integration: the relay the operator watches --------------------------------------

// TestB548_BurstyUplinkStaysOnline — THE OPERATOR'S ROW. A bursty uplink (the live pattern:
// bursts shorter than the window, separated by answers) must leave the relay `online` and its
// column untouched, while every sample is recorded so the burst stays visible.
func TestB548_BurstyUplinkStaysOnline(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	now := time.Now().UTC()

	pattern := []string{"0", "0", "1", "0", "0", "1", "0", "0", "1", "0", "1", "0", "0", "1"} // no run reaches the window
	for i, dial := range pattern {
		b546StubProbe(t, b546Detail(dial), nil)
		out := m.refreshUplinkVerdicts(b546Nodes())
		if got := out["emilia"]; got != headscale.UplinkYes {
			t.Fatalf("tick %d (dial=%s) reported %s, want yes — a burst is not a measurement", i+1, dial, got)
		}
		if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
			t.Fatalf("tick %d stored %d, want %d (yes)", i+1, got, db.RelayIPv6Yes)
		}
		snap, ok := m.computeSnapshot(b546Nodes()[0], now, out["emilia"])
		if !ok || snap.State != "online" {
			t.Fatalf("tick %d state = %q (ok=%v), want online", i+1, snap.State, ok)
		}
	}

	history, err := db.GetGlobalSetting(d, V6SamplesKey("emilia"), "")
	if err != nil {
		t.Fatalf("read window: %v", err)
	}
	var want strings.Builder
	for _, dial := range pattern {
		if dial == "1" {
			want.WriteString("y")
		} else {
			want.WriteString("n")
		}
	}
	all := want.String()
	if len(all) > V6SampleWindow {
		all = all[len(all)-V6SampleWindow:]
	}
	if history != all {
		t.Fatalf("window = %q, want every measured sample recorded in order (%q)", history, all)
	}
}

// TestB548_SustainedSilenceDegrades — and when the relay really is silent for the whole window,
// the page must still accuse it (and B547's route withhold follows the same column).
func TestB548_SustainedSilenceDegrades(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil)

	for i := 1; i <= V6SampleWindow; i++ {
		out := m.refreshUplinkVerdicts(b546Nodes())
		want := headscale.UplinkYes
		if i == V6SampleWindow {
			want = headscale.UplinkNo
		}
		if got := out["emilia"]; got != want {
			t.Fatalf("tick %d of %d reported %s, want %s", i, V6SampleWindow, got, want)
		}
	}
	snap, ok := m.computeSnapshot(b546Nodes()[0], time.Now().UTC(), headscale.UplinkNo)
	if !ok || snap.State != "degraded" {
		t.Fatalf("state after %d consecutive NOs = %q (ok=%v), want degraded", V6SampleWindow, snap.State, ok)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6No {
		t.Fatalf("stored column = %d, want %d (no) — B547 withholds ::/0 from this column", got, db.RelayIPv6No)
	}
}

// TestB548_OneYesRestoresImmediately — the mirror direction: a relay that answers again must not
// stay degraded until the window drains, or the page would flap the other way.
func TestB548_OneYesRestoresImmediately(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil)
	for i := 0; i < V6SampleWindow; i++ {
		m.refreshUplinkVerdicts(b546Nodes())
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6No {
		t.Fatalf("precondition: stored = %d, want no", got)
	}

	b546StubProbe(t, b546Detail("1"), nil)
	out := m.refreshUplinkVerdicts(b546Nodes())
	if got := out["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("verdict after one YES = %s, want yes", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
		t.Fatalf("stored after one YES = %d, want %d (yes)", got, db.RelayIPv6Yes)
	}
}

// TestB548_WindowSurvivesARestart — the confirmation must not need in-memory state: the monitor
// restarts on every deploy and an operator must not see the run reset.
func TestB548_WindowSurvivesARestart(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil)

	for i := 0; i < V6SampleWindow-1; i++ {
		m.refreshUplinkVerdicts(b546Nodes())
	}

	// A fresh monitor over the same database: the window continues instead of restarting.
	restarted := &ExitNodeMonitor{DB: db.NewResettableDB(d), OfflineAfter: 2 * time.Minute}
	if got := restarted.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkNo {
		t.Fatalf("after a restart the last sample of the window reported %s, want no", got)
	}
}

// TestB548_HoldIsJournalled — a held sample must be explained, with its window.
func TestB548_HoldIsJournalled(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	b546StubProbe(t, b546Detail("0"), nil)
	m.refreshUplinkVerdicts(b546Nodes())
	if !strings.Contains(buf.String(), "B548 emilia sample no held at yes") {
		t.Fatalf("a held NO was not explained: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "NO run 1/"+strconv.Itoa(V6SampleWindow)) {
		t.Fatalf("the hold line does not describe the window: %s", buf.String())
	}
}

// TestB548_InformationalTLSIsLoggedOncePerTransition — the relay's own handshake is not the client
// path, but it must still be visible exactly when the fact appears (once, not every tick).
func TestB548_InformationalTLSIsLoggedOncePerTransition(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b548Detail, nil)

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	m.refreshUplinkVerdicts(b546Nodes())
	first := strings.Count(buf.String(), "handshake does not complete")
	m.refreshUplinkVerdicts(b546Nodes())
	total := strings.Count(buf.String(), "handshake does not complete")

	if first != 1 {
		t.Fatalf("handshake lines on the first tick = %d, want 1: %s", first, buf.String())
	}
	if total != 1 {
		t.Errorf("handshake lines after two ticks = %d, want 1 — a permanent fact must not flood the journal", total)
	}
}

// TestB548_StaticAbsenceTakesTheShortRun — the refinement B548 needed after the first cut: a
// relay with no global v6 ADDRESS (or no v6 route) is not «bursty», it is incapable — nothing can
// leave such a host until the operator fixes it. Two samples are enough, so the state and the
// `::/0` withhold follow within ten minutes instead of an hour.
func TestB548_StaticAbsenceTakesTheShortRun(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	// addr=0 route=0 → the static case; the verdict line carries the reason.
	b546StubProbe(t, "SKYGATE_UPLINK_V6_DETAIL addr=0 route=0 fwd=1 nat=0 fw6=1 dial=2 tls=2\nSKYGATE_UPLINK_V6=no reason=noaddr", nil)

	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("first static sample reported %s, want it held at yes (one sample is not a measurement)", got)
	}
	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkNo {
		t.Fatalf("second static sample reported %s, want no — a host with no v6 address cannot serve v6", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6No {
		t.Fatalf("stored column = %d, want %d (no)", got, db.RelayIPv6No)
	}
}

// TestB548_AvailablePathKeepsTheLongRun — the same two NO samples, but the address and route are
// present: that is availability failing, not a missing capability, so the relay must stay online
// (this is exactly the emilia row the operator reported).
func TestB548_AvailablePathKeepsTheLongRun(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil) // addr=1 route=1, dial=0

	for i := 0; i < V6StaticRun+2; i++ {
		if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkYes {
			t.Fatalf("tick %d reported %s, want yes — an available path is judged over the window", i+1, got)
		}
	}
}
