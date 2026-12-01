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
// These tests pin the translation, the confirmation rule (two consecutive NOs), and the
// write itself.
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

func TestB546_OneNoIsHeldUntilConfirmed(t *testing.T) {
	cases := []struct {
		name                       string
		probed, stored, prevSample headscale.UplinkVerdict
		want                       headscale.UplinkVerdict
	}{
		{"one NO over a yes is held", headscale.UplinkNo, headscale.UplinkYes, headscale.UplinkYes, headscale.UplinkYes},
		{"one NO over an unknown is held", headscale.UplinkNo, headscale.UplinkYes, headscale.UplinkUnknown, headscale.UplinkYes},
		{"a NO preceded by a NO is the measurement", headscale.UplinkNo, headscale.UplinkYes, headscale.UplinkNo, headscale.UplinkNo},
		{"recovery is immediate", headscale.UplinkYes, headscale.UplinkNo, headscale.UplinkNo, headscale.UplinkYes},
		{"unknown is never upgraded to yes", headscale.UplinkUnknown, headscale.UplinkYes, headscale.UplinkYes, headscale.UplinkUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := effectiveUplinkVerdict(c.probed, c.stored, c.prevSample)
			if got != c.want {
				t.Fatalf("effectiveUplinkVerdict(probed=%s stored=%s prev=%s) = %s, want %s",
					c.probed, c.stored, c.prevSample, got, c.want)
			}
		})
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

// TestB546_NoNeedsTwoSamplesAndIsNeverStoredAsYes — the inversion the old cast produced,
// plus the confirmation rule: a single NO is recorded in the EVIDENCE, not in the column.
func TestB546_NoNeedsTwoSamplesAndIsNeverStoredAsYes(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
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

	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkNo {
		t.Fatalf("second consecutive NO reported %s, want no", got)
	}
	if got := b546StoredUplink(t, d); got != db.RelayIPv6No {
		t.Fatalf("stored after two NOs = %d, want %d (RelayIPv6No)", got, db.RelayIPv6No)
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

// TestB546_TwoConsecutiveNoDegrade — and when the relay really is broken, two ticks are
// enough: the page must still be able to accuse.
func TestB546_TwoConsecutiveNoDegrade(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b546StubProbe(t, b546Detail("0"), nil)
	now := time.Now().UTC()

	m.refreshUplinkVerdicts(b546Nodes())
	second := m.refreshUplinkVerdicts(b546Nodes())
	if got := second["emilia"]; got != headscale.UplinkNo {
		t.Fatalf("second consecutive NO = %s, want no", got)
	}
	snap, ok := m.computeSnapshot(b546Nodes()[0], now, second["emilia"])
	if !ok || snap.State != "degraded" {
		t.Fatalf("state after two bad samples = %q (ok=%v), want degraded", snap.State, ok)
	}
}

// TestB546_ProbeErrorKeepsTheStoredVerdict — an unreadable probe is not evidence, and
// the fallback must read the column on the RIGHT scale (pre-B546 db 1 = yes read as no).
func TestB546_ProbeErrorKeepsTheStoredVerdict(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b546StubProbe(t, "", stubbedProbeError("ssh: connect to host 192.0.2.9 port 22: Connection timed out"))

	if got := m.refreshUplinkVerdicts(b546Nodes())["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("verdict after a probe error = %s, want the stored yes", got)
	}
}

// stubbedProbeError is the transport failure the probe reports over ssh.
type stubbedProbeError string

func (e stubbedProbeError) Error() string { return string(e) }
