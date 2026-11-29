package admin

import (
	"fmt"
	"net/http"
	"strings"

	"skygate/internal/cluster"
	"skygate/internal/db"
)

// ---------- POST /admin/cluster/upgrade (B222) ---------------------
//
// PostAdminClusterUpgrade is the B222 (Phase 4.2)
// rolling-upgrade entry point. Two modes via the
// `target` form field:
//
//   - target=<hostname>: upgrade that ONE node
//     (drain → wait for /healthz to report the new
//     build → rejoin).
//   - target=all: iterate every ready+failed node
//     (B222's "rolling all" mode), upgrading one
//     at a time, stopping on first error.
//
// Both modes use cluster.UpgradeOrchestrator
// (internal/cluster/upgrade.go). The handler
// itself is synchronous — the per-node /healthz
// poll can take up to 5 minutes (the orchestrator's
// default HealthTimeout), and the "all" mode
// multiplies that by the number of nodes. The
// future B222.1 will add an async run + SSE
// progress stream; for v1 the operator gets a
// 303 to /admin/cluster on success, an error
// flash on failure.
//
// B221: the handler writes a
// `cluster.upgrade.fail` audit row via the
// orchestrator on the failure path (B222
// writes the success transitions to
// cluster_audit via DrainNode + RejoinNode —
// the B215 /admin/ha filter surfaces those).
//
// Self-upgrade guard: refuses to upgrade the
// orchestrating node. The orchestrator IS
// skygate, and the upgrade process restarts
// skygate. The check matches s.SelfHostname
// (the same value /admin/ha uses for its
// "self row" guards). On the "all" mode the
// orchestrator's own node is SKIPPED (not an
// error) — the "self" upgrade is a separate
// manual one-off (operator pushes the binary
// via the B150 S3 flow + restart).
func (s *Service) PostAdminClusterUpgrade(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		clusterRedirect(w, r, "", "Form parse error: "+err.Error())
		return
	}
	clusterID := "skygate-staging"
	target := strings.TrimSpace(r.FormValue("target"))
	if target == "" {
		clusterRedirect(w, r, "", "target is required (use a hostname or 'all')")
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))

	// Self-upgrade guard for the per-node mode.
	// The "all" mode skips self (handled by the
	// orchestrator's UpgradeAll), but for the
	// per-node mode the operator might type
	// their own hostname by mistake — refuse
	// with a clear message instead of starting
	// the upgrade.
	if target != "all" && target == s.SelfHostname {
		clusterRedirect(w, r, "", "refusing to upgrade self ("+s.SelfHostname+") — run the upgrade from a peer node, then ssh here and run `skygate deploy pull` + restart manually")
		return
	}

	// Build the orchestrator with the live build
	// string (so waitForBuild can match it). The
	// 5-min HealthTimeout + 2-s poll interval
	// match the defaults documented on the struct.
	orch := cluster.NewUpgradeOrchestrator(s.BuildVersion)
	if err := r.Context().Err(); err != nil {
		clusterRedirect(w, r, "", "context cancelled before upgrade started: "+err.Error())
		return
	}
	if target == "all" {
		if err := orch.UpgradeAll(r.Context(), s.dbc(), clusterID, c.Username, reason); err != nil {
			clusterRedirect(w, r, "", "upgrade all: "+err.Error())
			return
		}
		clusterRedirect(w, r, "Upgrade all (rolling) complete.", "")
		return
	}
	if err := orch.UpgradeNode(r.Context(), s.dbc(), clusterID, target, c.Username, reason); err != nil {
		clusterRedirect(w, r, "", "upgrade "+target+": "+err.Error())
		return
	}
	clusterRedirect(w, r, "Upgrade complete for "+target+".", "")
}

// ---------- POST /admin/cluster/discover (B223) --------------------
//
// PostAdminClusterDiscover is the B223 (Phase 4.3)
// "run Tailscale discovery now" entry point.
// The background ticker (started at boot in
// cmd/skygate/main.go) runs the same function
// every 5 min — the operator uses this HTTP
// handler to force an immediate run after, e.g.,
// adding a new node to the tailnet.
//
// Behaviour:
//   - runs cluster.DiscoverNewNodes (returns the
//     list of Tailscale peers not yet in
//     cluster_node)
//   - for each new node, runs
//     cluster.EnsureDiscoveredNode (INSERTs a
//     pending row + writes a node_discovered
//     cluster_audit row)
//   - writes a cluster.discovery.run
//     audit_log row (the "I ran discovery" trail)
//   - 303s back to /admin/cluster with an
//     "ok=Discovered N new nodes" flash
//
// Failure modes:
//   - Tailscale not running (binary missing,
//     tailscaled down, JSON parse fail): the
//     handler returns 303 with an
//     "err=discovery failed: <reason>" flash.
//     The page shows the error; the next
//     background tick will retry.
//   - DB error during INSERT: same — 303 with
//     err= flash. The node that failed to
//     insert is skipped (we don't half-insert).
//
// B221: the per-node audit row uses
// cluster_audit (consistent with the rest of
// the per-node lifecycle events). The "run"
// audit row uses audit_log (consistent with
// the per-action operator trail).
func (s *Service) PostAdminClusterDiscover(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	clusterID := "skygate-staging"
	report, err := cluster.DiscoverNewNodes(r.Context(), s.dbc(), clusterID, s.DiscoveryTag, nil)
	if err != nil {
		_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.discovery.error",
			fmt.Sprintf("error=%q", err.Error()), "", "")
		clusterRedirect(w, r, "", "discovery failed: "+err.Error())
		return
	}
	// B359: the panel-only bootstrap has one precondition the operator cannot
	// see from the cluster page — the `infra` portal user must be linked to a
	// headscale user, because that is whose preauth key the onboard action
	// mints. Say so here, where the operator is already looking at candidates,
	// instead of on the new host after a VM has been provisioned.
	infraLinked, ierr := cluster.InfraUserLinked(s.dbc())
	if ierr == nil && !infraLinked {
		report.Rejected = append(report.Rejected, cluster.DiscoveryRejection{
			Hostname: "infra", IP: "", Reason: cluster.SkipNoInfraUser,
		})
	}
	peers := report.ToAdopt
	discovered := 0
	for _, p := range peers {
		if err := cluster.EnsureDiscoveredNode(s.dbc(), clusterID, p.Hostname, p.TailscaleIP, c.Username); err != nil {
			// Log + continue. A single bad
			// row shouldn't abort the
			// whole discovery tick.
			_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.discovery.error",
				fmt.Sprintf("hostname=%q error=%q", p.Hostname, err.Error()), "cluster_node", p.Hostname)
			continue
		}
		discovered++
	}
	// Run-level audit row (no specific target). B359 adds the skip counts, so a
	// discovery pass that adopted nothing because every peer was a relay is
	// distinguishable in the audit trail from one that found no peers at all.
	runDetail := fmt.Sprintf("discovered=%d total_peers=%d tag_filter=%q skipped=%d",
		discovered, discoveryScannedTotal(report), s.DiscoveryTag, len(report.Rejected))
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.discovery.run", runDetail, "", "")
	// B359: every peer the predicate refused is NAMED in the flash. Pre-B359
	// they simply did not appear, which read as "there is nothing out there"
	// while three exit-node relays sat in the node table as failed standbys.
	skipNote := discoverySkipNote(report)
	if skipNote != "" {
		_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.discovery.skip",
			fmt.Sprintf("%s tag_filter=%q", skipNote, s.DiscoveryTag), "", "")
	}
	if discovered == 0 {
		okMsg := fmt.Sprintf("Tailscale discovery: 0 new nodes (scanned %d peers, tag filter %q).", discoveryScannedTotal(report), s.DiscoveryTag)
		if skipNote != "" {
			okMsg += " " + skipNote
		}
		clusterRedirect(w, r, okMsg, "")
		return
	}
	okMsg := fmt.Sprintf("Discovered %d new node(s) from Tailscale — see pending rows on /admin/cluster for the Approve button.", discovered)
	if skipNote != "" {
		okMsg += " " + skipNote
	}
	clusterRedirect(w, r, okMsg, "")
}

// discoveryScannedTotal is the honest "scanned N peers" number: the peers the
// pass adopted, the peers it refused by name, and the peers it never considered
// (self, offline, tag-filtered). B359 — the pre-B359 flash counted only the
// adoptable list, so "scanned 3 peers" could print while 14 devices were
// examined.
func discoveryScannedTotal(report cluster.Report) int {
	return len(report.ToAdopt) + len(report.Rejected) + report.NotCandidate
}

// discoverySkipNote renders the "these peers were NOT adopted, and here is why"
// sentence for the flash and the audit row (B359). It groups by reason so the
// sentence stays short on a tailnet with many devices, and it always names the
// exit-node relay case explicitly — that is the refusal the operator must be
// able to act on.
func discoverySkipNote(report cluster.Report) string {
	if len(report.Rejected) == 0 {
		return ""
	}
	counts := map[cluster.DiscoverySkipReason]int{}
	for _, r := range report.Rejected {
		counts[r.Reason]++
	}
	var parts []string
	for _, reason := range []cluster.DiscoverySkipReason{
		cluster.SkipRelayExitTag,
		cluster.SkipRelayExitServer,
		cluster.SkipIPv6Only,
		cluster.SkipNoAddress,
		cluster.SkipNoHostname,
		cluster.SkipAlreadyClusterMember,
		cluster.SkipNoInfraUser,
		cluster.SkipNotSkygateHost,
	} {
		if n := counts[reason]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", reason, n))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("Not adopted as skygate hosts: %s. A relay is never a skygate host; see /admin/cluster for the per-node reason and the next action.",
		strings.Join(parts, ", "))
}

// ---------- POST /admin/cluster/invite/generate (B200) ----------------
