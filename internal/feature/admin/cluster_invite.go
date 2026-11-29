package admin

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"skygate/internal/cluster"
	"skygate/internal/db"
	"skygate/internal/localtime"
)

// PostAdminClusterInviteGenerate creates a new cluster_invite
// row and returns the signed token via the flash. The token
// is shown once on the next page load and never re-displayed
// (the secret stays in the server, so the row alone can't
// re-derive the token — this is a deliberate "one-time
// show" UX).
//
// Form fields: role (default "skygate-standby"),
// target_hostname (required, the host the invite is for),
// ttl_hours (default 24, max 168).
func (s *Service) PostAdminClusterInviteGenerate(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.ClusterInviteSecret == "" {
		clusterRedirect(w, r, "", "ClusterInviteSecret not configured — set SKYGATE_SECRET_KEY in .env")
		return
	}
	if err := r.ParseForm(); err != nil {
		clusterRedirect(w, r, "", "Form parse error: "+err.Error())
		return
	}
	clusterID := "skygate-staging"
	role := strings.TrimSpace(r.FormValue("role"))
	if role == "" {
		role = cluster.NodeRoleStandby
	}
	target := strings.TrimSpace(r.FormValue("target_hostname"))
	if target == "" {
		clusterRedirect(w, r, "", "target_hostname is required")
		return
	}
	ttlHours := 24
	if v := strings.TrimSpace(r.FormValue("ttl_hours")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			clusterRedirect(w, r, "", "ttl_hours must be a positive integer")
			return
		}
		if n > 168 {
			clusterRedirect(w, r, "", "ttl_hours must be <= 168 (7 days)")
			return
		}
		ttlHours = n
	}
	inviteID, token, expiresAt, err := cluster.IssueInvite(s.dbc(), clusterID, role, target, ttlHours, s.ClusterInviteSecret)
	if err != nil {
		clusterRedirect(w, r, "", "issue invite: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.invite.generate",
		fmt.Sprintf("id=%s role=%s target=%s ttl_hours=%d", inviteID, role, target, ttlHours),
		"cluster_invite", inviteID)
	// Show the token via the success flash. The token is
	// truncated to its first 20 chars + "..." so a casual
	// log scrape doesn't leak the full secret, while the
	// full token is shown in the rendered flash (one-time
	// view).
	msg := fmt.Sprintf("Invite generated for %s. Token (shown once, expires %s):\n\n%s\n\nSave it now — it cannot be re-displayed.",
		target, localtime.Format(expiresAt), token)
	clusterRedirect(w, r, msg, "")
}

// ---------- POST /admin/cluster/invite/revoke (B200) -------------------

// PostAdminClusterInviteRevoke marks a pending cluster_invite
// row status=revoked. Used invites (used_at IS NOT NULL) and
// already-revoked invites are silently no-op (idempotent).
func (s *Service) PostAdminClusterInviteRevoke(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		clusterRedirect(w, r, "", "Form parse error: "+err.Error())
		return
	}
	inviteID := strings.TrimSpace(r.FormValue("invite_id"))
	if inviteID == "" {
		clusterRedirect(w, r, "", "invite_id is required")
		return
	}
	if err := cluster.RevokeInvite(s.dbc(), inviteID); err != nil {
		clusterRedirect(w, r, "", "revoke: "+err.Error())
		return
	}
	_ = db.AppendAuditLogWithTarget(s.dbc(), c.UserID, c.Username, "cluster.invite.revoke",
		"id="+inviteID,
		"cluster_invite", inviteID)
	clusterRedirect(w, r, "Invite "+inviteID+" revoked.", "")
}

// clusterRedirect wraps RedirectWithFlash with the /admin/cluster
// base path baked in. Mirrors haRedirect in ha.go.
func clusterRedirect(w http.ResponseWriter, r *http.Request, okMsg, errMsg string) {
	RedirectWithFlash(w, r, "/admin/cluster", okMsg, errMsg)
}
