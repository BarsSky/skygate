// exit_verdict_b546_test.go — B546 (2026-12-01)
//
// The operator: «почему постоянно скачет emilia с online до degraded?» Measured on the
// live host, two defects produced exactly that:
//
//		20:05 degraded → 20:10 online → 20:15 degraded → 20:20 online → 20:25 degraded → 20:30 online
//
//	 1. The v6 verdict was stored on the WRONG SCALE. `int(verdict)` wrote headscale's
//	    0/1/2 into a column whose domain is -1/0/1: a YES was rejected by the db guard
//	    (19 log lines in two hours) and a NO was stored as YES. The monitor's fallback
//	    then read db 1 (=yes) back as headscale "no".
//
//	 2. emilia's IPv6 egress is bursty (measured: a ~2-minute window where all 11 dial
//	    samples failed, then 5/5 on every target). With no hysteresis, one bad sample
//	    wrote degraded and the next good one wrote online — every five-minute tick.
//
// These tests pin the translation and the write itself. **RENEGOTIATED BY B548:** the
// confirmation rule tested here used to be «two consecutive NOs» (`effectiveUplinkVerdict`);
// live measurement showed a bursty uplink reaches that routinely, so the rule is now a WINDOW
// (three consecutive NOs degrade, one YES in the last hour restores) and it is tested in
// `exit_verdict_b548_test.go` — one owner per behaviour, no duplicated spec.
package monitoring

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"skygate/internal/db"
	"skygate/internal/headscale"
)

// --- pure: the two scales ---------------------------------------------------------

func TestB546_VerdictScaleRoundTrip(t *testing.T) {
	cases := []struct {
		v      headscale.UplinkVerdict
		dbWant int
	}{
		{headscale.UplinkUnknown, db.RelayIPv6Unknown},
		{headscale.UplinkNo, db.RelayIPv6No},
		{headscale.UplinkYes, db.RelayIPv6Yes},
	}
	for _, c := range cases {
		if got := relayUplinkToDB(c.v); got != c.dbWant {
			t.Errorf("relayUplinkToDB(%s) = %d, want %d", c.v, got, c.dbWant)
		}
		if got := relayUplinkFromDB(c.dbWant); got != c.v {
			t.Errorf("relayUplinkFromDB(%d) = %s, want %s", c.dbWant, got, c.v)
		}
		if back := relayUplinkFromDB(relayUplinkToDB(c.v)); back != c.v {
			t.Errorf("round trip of %s = %s", c.v, back)
		}
	}
	// Pre-B546 the write path passed headscale's 2 straight through; the db guard
	// rejected it. The mapping exists so that can never happen again.
	if relayUplinkToDB(headscale.UplinkYes) == 2 {
		t.Fatal("UplinkYes still maps to 2 — that is the value the db column rejects")
	}
	// A corrupt/legacy value must read as UNKNOWN, never as an accusation.
	for _, bad := range []int{2, 7, -5} {
		if got := relayUplinkFromDB(bad); got != headscale.UplinkUnknown {
			t.Errorf("relayUplinkFromDB(%d) = %s, want unknown", bad, got)
		}
	}
}

// TestB546_OneNoIsNotEnough — B548 replaced B546's own confirmation function
// (`effectiveUplinkVerdict`) with the window, so this test states the invariant that survived
// the change and the one B548 tightened: ONE NO does not move a working relay, and neither do
// TWO — the run, not the neighbour, is the measurement. The positive half (what degrades a
// relay) lives in `TestB548_ThreeConsecutiveNoDegrade`.
func TestB546_OneNoIsNotEnough(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil)

	first := m.refreshUplinkVerdicts(b546Nodes())
	if got := first["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("one NO reported %s, want yes", got)
	}
	second := m.refreshUplinkVerdicts(b546Nodes())
	if got := second["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("two NOs reported %s, want yes — B546's rule reached degraded here and that was the flapping", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
		t.Fatalf("stored column = %d after two NOs, want %d (yes)", got, db.RelayIPv6Yes)
	}
}

// --- integration: the write, and the state it produces -----------------------------

func b546SQLite(t *testing.T) *sql.DB {
	t.Helper()
	dsn := "file:b546_" + strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) +
		"?mode=memory&cache=shared"
	_, d, err := db.OpenWithDialect(dsn)
	if err != nil {
		t.Skipf("sqlite dialect unavailable: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.ApplyMigrations(d, db.DialectSQLite); err != nil {
		t.Fatalf("ApplyMigrations(sqlite): %v", err)
	}
	return d
}

func b546Monitor(t *testing.T) (*ExitNodeMonitor, *sql.DB) {
	t.Helper()
	d := b546SQLite(t)
	if _, err := d.Exec(`INSERT INTO exit_servers (node_id, hostname, tailscale_ip) VALUES ('3','emilia','100.64.0.3')`); err != nil {
		t.Fatalf("seed exit_servers: %v", err)
	}
	return &ExitNodeMonitor{DB: db.NewResettableDB(d), OfflineAfter: 2 * time.Minute}, d
}

func b546SeedUplink(t *testing.T, d *sql.DB, v int) {
	t.Helper()
	if _, err := d.Exec(`UPDATE exit_servers SET ipv6_uplink=? WHERE hostname='emilia'`, v); err != nil {
		t.Fatalf("seed ipv6_uplink: %v", err)
	}
}

func b546StoredUplink(t *testing.T, d *sql.DB) int {
	t.Helper()
	var v int
	if err := d.QueryRow(`SELECT ipv6_uplink FROM exit_servers WHERE hostname='emilia'`).Scan(&v); err != nil {
		t.Fatalf("read ipv6_uplink: %v", err)
	}
	return v
}

// b546Detail builds the evidence line for a verdict, because the NEXT tick derives the
// previous sample from exactly this stored text.
func b546Detail(dial string) string {
	return "SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=1 fw6=1 dial=" + dial
}

func b546StubProbe(t *testing.T, detail string, err error) {
	t.Helper()
	ev := headscale.ParseUplinkEvidence(detail)
	old := probeRelayUplinkEvidenceFn
	probeRelayUplinkEvidenceFn = func(string, string, string) (headscale.UplinkEvidence, error) {
		return ev, err
	}
	t.Cleanup(func() { probeRelayUplinkEvidenceFn = old })
}

func b546Nodes() []headscale.NodeView {
	return []headscale.NodeView{{ID: "3", Hostname: "emilia", Online: true, IsExitNode: true,
		Tags: []string{"tag:exit-node"}, AvailableRoutes: []string{"0.0.0.0/0", "::/0"},
		ApprovedRoutes: []string{"0.0.0.0/0", "::/0"}}}
}

// TestB546_HealthyAnswerIsStoredOnTheDBScale — the write that used to fail every tick.
func TestB546_HealthyAnswerIsStoredOnTheDBScale(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Unknown)
	b546StubProbe(t, b546Detail("1"), nil)

	out := m.refreshUplinkVerdicts(b546Nodes())
	if got := out["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("effective verdict = %s, want yes", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
		t.Fatalf("stored = %d, want %d (RelayIPv6Yes) — pre-B546 this write was rejected and the column kept a stale value", got, db.RelayIPv6Yes)
	}
}

// TestB546_NoIsNeverStoredAsYes — the inversion the old cast produced. One NO is recorded in
// the EVIDENCE and in the window, and the COLUMN keeps the confirmed verdict.
func TestB546_NoIsNeverStoredAsYes(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b548StubMTU(t)
	b546StubProbe(t, b546Detail("0"), nil) // the live symptom: everything passed except the dial

	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("first NO reported %s, want it held at yes", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
		t.Fatalf("stored after one NO = %d, want %d — the CONFIRMED verdict stays, and a NO is never stored as YES", got, db.RelayIPv6Yes)
	}
	// The raw sample must be recorded, or the next tick cannot confirm anything.
	detail, err := db.GetGlobalSetting(d, headscale.UplinkEvidenceKey("emilia"), "")
	if err != nil || !strings.Contains(detail, "dial=0") {
		t.Fatalf("evidence after the first NO = %q (%v), want it to carry dial=0", detail, err)
	}
	if history, _ := db.GetGlobalSetting(d, V6SamplesKey("emilia"), ""); history != "n" {
		t.Fatalf("window after one NO = %q, want \"n\"", history)
	}
}

// TestB546_SingleFlakySampleDoesNotFlipTheState — the operator's flapping row: a lone bad
// sample leaves the state online, and a good sample right after restores the verdict
// without the page ever having shown degraded.
func TestB546_SingleFlakySampleDoesNotFlipTheState(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	now := time.Now().UTC()

	b546StubProbe(t, b546Detail("0"), nil)
	first := m.refreshUplinkVerdicts(b546Nodes())
	if got := first["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("one bad sample reported %s, want yes", got)
	}
	if snap, ok := m.computeSnapshot(b546Nodes()[0], now, first["emilia"]); !ok || snap.State != "online" {
		t.Fatalf("state after one bad sample = %q (ok=%v), want online — one sample is not a measurement", snap.State, ok)
	}

	// A good sample immediately afterwards is the truth again, still without a degraded tick.
	b546StubProbe(t, b546Detail("1"), nil)
	second := m.refreshUplinkVerdicts(b546Nodes())
	if got := second["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("recovery reported %s, want yes", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6Yes {
		t.Fatalf("stored after noisy-then-good = %d, want %d", got, db.RelayIPv6Yes)
	}
}

// TestB546_ProbeErrorKeepsTheStoredVerdict — an unreadable probe is not evidence, and
// the fallback must read the column on the RIGHT scale (pre-B546 db 1 = yes read as no).
// B548 adds the other half: an unreadable probe must not enter the WINDOW either.
func TestB546_ProbeErrorKeepsTheStoredVerdict(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b546StubProbe(t, "", stubbedProbeError("ssh: connect to host 192.0.2.9 port 22: Connection timed out"))

	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("verdict after a probe error = %s, want the stored yes", got)
	}
	if history, _ := db.GetGlobalSetting(d, V6SamplesKey("emilia"), ""); history != "" {
		t.Fatalf("window after a failed probe = %q, want empty — «не смогли спросить» is not a sample", history)
	}
}

// stubbedProbeError is the transport failure the probe reports over ssh.
type stubbedProbeError string

func (e stubbedProbeError) Error() string { return string(e) }
