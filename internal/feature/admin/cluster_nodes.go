package admin

import (
	"fmt"
	"net/http"
	"strings"

	"skygate/internal/cluster"
	"skygate/internal/db"
)

// PostAdminClusterNodeAdd appends a new cluster_node row.
// Form fields: hostname (required), tailscale_ip (optional),
// roles (comma-separated; default "skygate"), skygate_version
// (optional). The admin UI checks for duplicates first, but
// the DB has the ultimate say (B195 schema is the source of
// truth).
func (s *Service) PostAdminClusterNodeAdd(w http.ResponseWriter, r *http.Request) {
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
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	tailscaleIP := strings.TrimSpace(r.FormValue("tailscale_ip"))
	rolesRaw := strings.TrimSpace(r.FormValue("roles"))
	skygateVer := strings.TrimSpace(r.FormValue("skygate_version"))
	var roles []string
	if rolesRaw != "" {
		for _, p := range strings.Split(rolesRaw, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				roles = append(roles, p)
			}
		}
	}
	// Pre-check: reject duplicates with a clear message.
	if existing, err := cluster.LookupNode(s.dbc(), clusterID, hostname); err == nil && existing != nil {
		clusterRedirect(w, r, "", "hostname already in cluster_node: "+hostname)
		return
	}
	// B342.1: `cluster_node.cluster_id` FKs to `cluster.id`, and only the CLI
	// created that row (B211) — on a virgin primary this panel action therefore
	// failed with a foreign-key error. EnsureCluster is idempotent, so the panel can
	// bootstrap the cluster itself.
	if err := cluster.EnsureCluster(s.dbc(), clusterID, clusterID); err != nil {
		clusterRedirect(w, r, "", "ensure cluster row: "+err.Error())
		return
	}
	id, err := cluster.AddNode(s.dbc(), clusterID, hostname, tailscaleIP, roles, skygateVer)
	if err != nil {
		clusterRedirect(w, r, "", "add node: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.add",
		fmt.Sprintf("id=%s hostname=%s roles=%v", id, hostname, roles),
		"cluster_node", hostname)
	clusterRedirect(w, r, fmt.Sprintf("Added %s (id %s).", hostname, id), "")
}

// ---------- POST /admin/cluster/node/remove (B200) ---------------------

// PostAdminClusterNodeRemove deletes a cluster_node row by
// hostname. Idempotent — removing a non-existent row is a
// no-op (still 200 OK with a flash).
func (s *Service) PostAdminClusterNodeRemove(w http.ResponseWriter, r *http.Request) {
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
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	// Refuse to remove the self row — the operator would
	// lock themselves out of the admin UI on the next page
	// load (no cluster_node = the node is "unknown" and
	// several other admin features would misbehave).
	if hostname == s.SelfHostname {
		clusterRedirect(w, r, "", "cannot remove the self row ("+s.SelfHostname+") — use /admin/ha instead to take this node offline")
		return
	}
	if err := cluster.RemoveNode(s.dbc(), clusterID, hostname); err != nil {
		clusterRedirect(w, r, "", "remove: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.remove",
		"hostname="+hostname,
		"cluster_node", hostname)
	clusterRedirect(w, r, "Removed "+hostname+".", "")
}

// ---------- POST /admin/cluster/node/drain (B217) -----------------

// PostAdminClusterNodeDrain sets state=draining on a
// cluster_node row. Idempotent: draining an already-
// draining node is a no-op (no audit row, no error).
//
// Phase 2.2.4 partial — the "drain" half of "drain +
// leave + cleanup". The HA chain sees state=draining
// and the operator can still inspect the row. To
// actually remove it, the operator clicks "Drain &
// Remove" (PostAdminClusterNodeDrainRemove) or "Remove"
// (PostAdminClusterNodeRemove, the B200 force-delete).
//
// Refuses to drain the self row (operator would
// lock themselves out of the admin UI on the next
// page load, same as PostAdminClusterNodeRemove).
func (s *Service) PostAdminClusterNodeDrain(w http.ResponseWriter, r *http.Request) {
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
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	if hostname == s.SelfHostname {
		clusterRedirect(w, r, "", "cannot drain the self row ("+s.SelfHostname+") — use /admin/ha instead")
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if err := cluster.DrainNode(s.dbc(), clusterID, hostname, c.Username, reason); err != nil {
		clusterRedirect(w, r, "", "drain: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.drain",
		fmt.Sprintf("hostname=%s reason=%q", hostname, reason),
		"cluster_node", hostname)
	clusterRedirect(w, r, "Drained "+hostname+".", "")
}

// ---------- POST /admin/cluster/node/rejoin (B402) ---------

// PostAdminClusterNodeRejoin is the operator's own "Mark Ready".
//
// B402 (2026-10-20) — WHY THE BUTTON HAS TO EXIST. `cluster.RejoinNode` moves a row
// from `failed` (or `draining`) back to `ready`, and until now it was called from
// exactly ONE place: the rolling-upgrade orchestrator. Measured on the operator's
// installation: `svyatoslava` had been `state=failed` since 2026-10-09 17:40 — the HA
// elector's verdict when its heartbeats stopped — and then kept heartbeating every
// minute, and the row still said failed, because nothing but an upgrade run could
// reverse it. The page showed a dead standby that was demonstrably alive, and the only
// way out was hand-written SQL.
//
// The heartbeat path now reverses `failed → ready` by itself (a fresh authenticated
// heartbeat falsifies "no heartbeat for 3 intervals"), so this button covers the other
// two cases: a state that is stale for any other reason, and a `draining` node the
// operator wants back without a full upgrade.
func (s *Service) PostAdminClusterNodeRejoin(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		clusterRedirect(w, r, "", "Form parse error: "+err.Error())
		return
	}
	clusterID := cluster.DefaultClusterID
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	if hostname == s.SelfHostname {
		// The self row is the primary: marking it ready bypasses the elector's own
		// judgement about the hub, which is what /admin/ha is for.
		clusterRedirect(w, r, "", "the self row ("+s.SelfHostname+") is the primary — use /admin/ha")
		return
	}
	if err := cluster.RejoinNode(s.dbc(), clusterID, hostname, c.Username); err != nil {
		clusterRedirect(w, r, "", "mark ready: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.rejoin",
		fmt.Sprintf("hostname=%s (marked ready by hand)", hostname),
		"cluster_node", hostname)
	clusterRedirect(w, r, "Marked "+hostname+" ready.", "")
}

// ---------- POST /admin/cluster/node/drain-remove (B217) ---------

// PostAdminClusterNodeDrainRemove is the Phase 2.2
// "drain + leave + cleanup" combo. It sets state=draining
// first (so the HA chain sees the node go offline), then
// DELETEs the row, in one transaction. Both cluster_audit
// rows (node_drain + node_leave) are emitted in the same
// transaction so the audit trail is complete even if the
// process crashes mid-flight.
//
// This is the recommended remove path for an active
// (state=ready or state=failed) node. The raw
// PostAdminClusterNodeRemove (force DELETE) is the
// emergency fallback for stuck rows that won't leave
// via the normal flow.
func (s *Service) PostAdminClusterNodeDrainRemove(w http.ResponseWriter, r *http.Request) {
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
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	if hostname == s.SelfHostname {
		clusterRedirect(w, r, "", "cannot drain+remove the self row ("+s.SelfHostname+") — use /admin/ha instead")
		return
	}
	reason := strings.TrimSpace(r.FormValue("reason"))
	if err := cluster.DrainAndRemoveNode(s.dbc(), clusterID, hostname, c.Username, reason); err != nil {
		clusterRedirect(w, r, "", "drain+remove: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.drain_remove",
		fmt.Sprintf("hostname=%s reason=%q", hostname, reason),
		"cluster_node", hostname)
	clusterRedirect(w, r, "Drained and removed "+hostname+".", "")
}

// ---------- POST /admin/cluster/node/approve (B217) ----------------

// PostAdminClusterNodeApprove transitions a cluster_node
// row from state=pending to state=ready. Phase 2.2.3 —
// the explicit-approval gate.
//
// The pre-B217 path auto-transitioned pending→ready on
// the first successful heartbeat (cluster.Heartbeat
// still does this). The new button adds a manual gate:
// some deployments want admin sign-off before a new
// standby joins the HA chain. Operators who prefer
// auto-approval can simply not click the button — the
// auto-transition on first heartbeat still works.
//
// Idempotent: approving an already-ready node is a no-op.
// Approving a non-pending node (draining / failed) is
// rejected (no auto-recovery of failed nodes).
func (s *Service) PostAdminClusterNodeApprove(w http.ResponseWriter, r *http.Request) {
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
	hostname := strings.TrimSpace(r.FormValue("hostname"))
	if hostname == "" {
		clusterRedirect(w, r, "", "hostname is required")
		return
	}
	// Self-row guard. The Approve button is only
	// rendered for state=pending rows, so this is
	// defense-in-depth — but keep the consistent
	// "self rows are read-only via /admin/cluster"
	// guarantee with the other Phase 2.2 handlers.
	if hostname == s.SelfHostname {
		clusterRedirect(w, r, "", "cannot approve the self row ("+s.SelfHostname+") — re-run `skygate init` on the box to refresh it instead")
		return
	}
	if err := cluster.ApproveNode(s.dbc(), clusterID, hostname, c.Username); err != nil {
		clusterRedirect(w, r, "", "approve: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.node.approve",
		"hostname="+hostname,
		"cluster_node", hostname)
	clusterRedirect(w, r, "Approved "+hostname+".", "")
}
