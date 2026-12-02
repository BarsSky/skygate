// exit_verdict_b547_test.go — B547 (2026-12-01)
//
// The monitor's MTU measurement must be STORED (so the page can name the cause without
// ssh-ing on every render) and must NOT change the state ladder: the MTU explains a
// flapping verdict, it is not a second opinion about it.
package monitoring

import (
	"strings"
	"testing"

	"skygate/internal/db"
	"skygate/internal/headscale"
)

func b547StubMTU(t *testing.T, detail string) {
	t.Helper()
	ev := headscale.ParseMTUEvidence(detail)
	old := probeMTUFn
	probeMTUFn = func(string, string, string) (headscale.MTUEvidence, error) { return ev, nil }
	t.Cleanup(func() { probeMTUFn = old })
}

func TestB547_MTUEvidenceIsStored(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b546StubProbe(t, b546Detail("1"), nil)
	b547StubMTU(t, "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0")

	out := m.refreshUplinkVerdicts(b546Nodes())
	// The verdict itself is untouched by the MTU facts.
	if got := out["emilia"]; got != headscale.UplinkYes {
		t.Fatalf("verdict = %s, want yes — the MTU measurement must not change the state ladder", got)
	}
	got, err := db.GetGlobalSetting(d, headscale.MTUEvidenceKey("emilia"), "")
	if err != nil {
		t.Fatalf("read MTU evidence: %v", err)
	}
	if !strings.Contains(got, "pmtu6=1456") || !strings.Contains(got, "probing=0") {
		t.Fatalf("stored MTU evidence = %q, want the emilia facts", got)
	}
}

// TestB547_FailedMTUProbeKeepsTheStoredEvidence — an unreadable MTU probe is not a
// measurement of «no risk»: the previous line must stay.
func TestB547_FailedMTUProbeKeepsTheStoredEvidence(t *testing.T) {
	m, d := b546Monitor(t)
	b546SeedUplink(t, d, db.RelayIPv6Yes)
	b546StubProbe(t, b546Detail("1"), nil)
	if err := db.SetGlobalSetting(d, headscale.MTUEvidenceKey("emilia"), "iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	old := probeMTUFn
	probeMTUFn = func(string, string, string) (headscale.MTUEvidence, error) {
		return headscale.MTUEvidence{}, stubbedProbeError("ssh: timeout")
	}
	t.Cleanup(func() { probeMTUFn = old })

	m.refreshUplinkVerdicts(b546Nodes())
	got, _ := db.GetGlobalSetting(d, headscale.MTUEvidenceKey("emilia"), "")
	if !strings.Contains(got, "pmtu6=1456") {
		t.Fatalf("stored evidence = %q — a failed probe wiped a measurement", got)
	}
}
