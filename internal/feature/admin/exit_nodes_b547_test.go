// exit_nodes_b547_test.go — B547 (2026-12-01)
//
// The page's MTU facts are derived from the stored evidence line, never from a probe at
// render time. The emilia shape (interface 1500, path 1456, probing off) is the one that
// must be counted as a black-hole risk; a relay with the same numbers but probing on is
// already fine, and a full-size path is fine even with probing off.
package admin

import (
	"testing"

	"skygate/internal/db"
)

func TestB547_MTURiskIsCountedFromStoredEvidence(t *testing.T) {
	rows := []db.ExitServer{{Hostname: "emilia"}, {Hostname: "karolina"}, {Hostname: "sharlotta"}}
	nodes := []ExitNodeInfo{{Hostname: "emilia"}, {Hostname: "karolina"}, {Hostname: "sharlotta"}}
	mtu := map[string]string{
		// stored exactly as the monitor writes it: the probe's whole line, marker included
		"emilia":    "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0",
		"karolina":  "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=0 probing=1 clamp4=1 clamp6=1",
		"sharlotta": "SKYGATE_MTU_DETAIL iface=enp0s3 ifmtu=1500 pmtu6=1500 probing=0 clamp4=0 clamp6=0",
	}
	facts := buildIPv6Facts(nodes, rows, nil, mtu)
	if facts.MTURiskCount != 1 {
		t.Fatalf("MTURiskCount = %d, want 1 (only emilia has path<iface AND probing off)", facts.MTURiskCount)
	}
	if len(facts.MTU) != 3 {
		t.Fatalf("MTU rows = %d, want 3 (one per measured relay)", len(facts.MTU))
	}
	for _, row := range facts.MTU {
		switch row.Host {
		case "emilia":
			if !row.Risk {
				t.Errorf("emilia should be at risk, got %+v", row)
			}
			if row.Detail == "" || row.Detail[0] != 'i' {
				t.Errorf("the rendered detail should be the facts without the marker, got %q", row.Detail)
			}
		case "karolina", "sharlotta":
			if row.Risk {
				t.Errorf("%s should not be at risk, got %+v", row.Host, row)
			}
		}
	}
}

// TestB547_MarkerlessStoredLineIsStillParsed — an older/partial write must not read as
// «no facts» and silently drop the relay from the risk count.
func TestB547_MarkerlessStoredLineIsStillParsed(t *testing.T) {
	rows := []db.ExitServer{{Hostname: "emilia"}}
	nodes := []ExitNodeInfo{{Hostname: "emilia"}}
	facts := buildIPv6Facts(nodes, rows, nil, map[string]string{
		"emilia": "iface=enp0s3 ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0",
	})
	if facts.MTURiskCount != 1 {
		t.Fatalf("MTURiskCount = %d, want 1 — a marker-less line must still be parsed", facts.MTURiskCount)
	}
}
