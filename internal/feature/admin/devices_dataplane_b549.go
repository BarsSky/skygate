// devices_dataplane_b549.go — B549 (2026-12-05)
//
// /admin/devices used to answer ONE question about a device — «в сети или нет» —
// from the control plane. The operator's phone answered «online» for a whole
// morning while its WireGuard handshake had NEVER completed, so the page (and
// /my/devices, and the exit-node page) could not explain why the device got no
// routing through any relay. This file is the other half of the answer: it reads
// `tailscale status --json` from the host skygate runs on (the same reader the
// cluster discovery path already uses) and hands the page a per-IP verdict.
//
// WHY THE PAGE, NOT THE MONITOR: this is a READ-side fact. It changes nothing,
// withholds nothing and alerts nobody — a device whose tunnel is down is a fact
// the operator acts on (client VPN slot, client version, headscale version), and
// turning it into an alert would page someone about their own phone being
// asleep. The monitor/alert side already owns the states that change ROUTING.
package admin

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"

	"skygate/internal/cluster"
	"skygate/internal/db"
	"skygate/internal/feature/exit_rules"
)

// adminDataPlane reads the data-plane state once per page render.
//
// BEST-EFFORT BY DESIGN: an unreadable `tailscale status` is a fact about the
// host skygate runs on, not about the devices, so the page renders without the
// column rather than claiming «нет туннеля» for every row. Same rule as B538's
// «не смогли спросить ≠ нет».
func adminDataPlane(ctx context.Context) (byIP map[string]cluster.PeerDataPlane, neverHosts []string) {
	st, err := cluster.GetTailscaleStatus(ctx)
	if err != nil {
		log.Printf("admin/devices: B549 data-plane state unavailable (%v) — the table renders without the tunnel column", err)
		return nil, nil
	}
	now := time.Now()
	byIP = cluster.BuildDataPlaneSnapshot(st, now)
	return byIP, uniqueFoldHosts(cluster.NeverConnectedHosts(st, now))
}

// uniqueFoldHosts sorts and de-duplicates hostnames case-insensitively.
//
// Two registrations of one phone (the live `skybars-1` / `skybars-secure` case)
// must not make the banner read «2 devices»: the banner names the TUNNEL state,
// and the page's own rows still show every registration separately. Pure, so the
// duplication rule is testable without a tailnet.
func uniqueFoldHosts(hosts []string) []string {
	if len(hosts) == 0 {
		return nil
	}
	// CASE-INSENSITIVE order, because tailscale's hostnames are not stable in
	// case and EqualFold is the comparison the de-dup uses: sorting with
	// sort.Strings would put "SKYBARS-1" and "skybars-1" apart and let the very
	// duplicate this function exists to remove survive.
	sorted := append([]string(nil), hosts...)
	sort.Slice(sorted, func(i, j int) bool {
		li, lj := strings.ToLower(sorted[i]), strings.ToLower(sorted[j])
		if li != lj {
			return li < lj
		}
		// Deterministic tie-break: two spellings of one hostname must produce the
		// SAME banner on every render, or the page would look like it changed.
		return sorted[i] < sorted[j]
	})
	hosts = sorted
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if len(out) == 0 || !strings.EqualFold(out[len(out)-1], h) {
			out = append(out, h)
		}
	}
	return out
}

// deadRulesByHostname counts, per device hostname, the enabled rules whose
// exit_node_id does not match the device's EFFECTIVE exit pin.
//
// Extracted from GetAdminDevices (B549) so that page keeps its B525 budget: the
// counting is a pure function over rows the handler already loaded, and moving
// it here is a verbatim move — the predicate and the bucketing are unchanged.
func deadRulesByHostname(allRules []db.DeviceRule, prefByHostname map[string]string) map[string]int {
	out := map[string]int{}
	for _, r := range allRules {
		hn := strings.ToLower(r.DeviceName)
		if hn == "" {
			continue
		}
		if !exit_rules.IsRuleApplicable(r.ExitNodeID, prefByHostname[hn]) {
			out[hn]++
		}
	}
	return out
}
