package admin

import (
	"database/sql"
	"net/url"
	"strings"
)

// clusterNodeReasonAndNext is the B359 rule table for /admin/cluster: given the
// facts the page can read, WHICH named reason does this row carry, and WHAT is
// the next action? It is pure so the rule can be unit-tested without a server.
//
// The relay test comes first: a row whose host is an exit node is not a skygate
// host no matter what else is true about it (that is the whole of B359), so the
// page must never tell the operator to approve it as a standby.
//
// ownedBy is the node_owner_map username for the row, when one exists. It is
// the fact the manual bootstrap runbook required an INSERT for, so its absence
// is itself an actionable reason ("nobody owns this device — finish the
// onboarding"), not a silent blank.
func clusterNodeReasonAndNext(n clusterNodeRow, isRelayRow bool, ownedBy string) (reasonKey, actionKey string) {
	if isRelayRow {
		return "cluster.reason_foreign_relay", "cluster.action_foreign_relay"
	}
	if n.IsSelf {
		return "cluster.reason_self", "cluster.action_self"
	}
	switch n.State {
	case "pending":
		if ownedBy != "" {
			return "cluster.reason_pending_owned", "cluster.action_pending_owned"
		}
		return "cluster.reason_pending_new", "cluster.action_pending_new"
	case "ready":
		if ownedBy == "" {
			return "cluster.reason_ready_unowned", "cluster.action_ready_unowned"
		}
		return "cluster.reason_ready", "cluster.action_ready"
	case "draining":
		return "cluster.reason_draining", "cluster.action_draining"
	case "failed":
		if n.HeartbeatAlive {
			// B402: the state and the heartbeat disagree, and the heartbeat is the
			// fresher fact. Say so, and point at the button that settles it.
			return "cluster.reason_failed_heartbeat_alive", "cluster.action_failed_heartbeat_alive"
		}
		if n.HealthReason != "" {
			return "cluster.reason_failed", "cluster.action_failed"
		}
		return "cluster.reason_failed_unknown", "cluster.action_failed"
	case "degraded":
		// B464: the agent is alive and authenticating, but it reported that its host
		// cannot serve (no web server answering, or the instance says its database is
		// unreachable). The measured sentence is the whole value of this state — a
		// degraded row whose reason says nothing would be indistinguishable from the
		// "ready" lie it replaced, so both branches are explicit.
		if n.HealthReason != "" {
			return "cluster.reason_degraded", "cluster.action_degraded"
		}
		return "cluster.reason_degraded_unknown", "cluster.action_degraded"
	}
	return "cluster.reason_unknown", "cluster.action_unknown"
}

// sameBuild reports whether a node's reported build equals the hub's.
//
// Compared verbatim on purpose: the "+<commit>" suffix is part of the identity, so a
// standby running the same release from a different commit is drift too. An empty side
// means "not measured" and is never reported as drift (a node that has not heartbeated
// since B402 cannot have reported one yet).
func sameBuild(nodeBuild, hubBuild string) bool {
	a, b := strings.TrimSpace(nodeBuild), strings.TrimSpace(hubBuild)
	if a == "" || b == "" {
		return true
	}
	return strings.EqualFold(a, b)
}

// parsePGTextArray parses a postgres TEXT[] literal of the
// form "{a,b,c}" into a []string. Empty / NULL returns nil.
// The pgx driver returns TEXT[] as a Go []string directly,
// but only when the column is nullable; for non-nullable
// TEXT[] columns it can fall back to the literal form.
// We handle both cases.
//
// (For Phase 2.1 this is good enough; the cluster_node
// insert path will write proper arrays via pgx, so on the
// read path the []string form is what we usually get. The
// string form is the fallback.)
func parsePGTextArray(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" || s == "NULL" {
		return nil
	}
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		// not array literal — return as-is wrapped in a slice
		return []string{s}
	}
	inner := s[1 : len(s)-1]
	if inner == "" {
		return nil
	}
	// Naive split on comma — good enough for our short role
	// lists ("skygate", "patroni-primary", etc.). If a role
	// ever contains a comma or quote, we'll need a proper
	// array parser; right now there is no such role.
	parts := strings.Split(inner, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// strip surrounding quotes if pgx wrapped them
		if len(p) >= 2 && p[0] == '"' && p[len(p)-1] == '"' {
			p = p[1 : len(p)-1]
		}
		out = append(out, p)
	}
	return out
}

// parseClusterChain renders the cluster.chain JSONB as a
// human-readable line per member. For the empty / null /
// malformed case we return nil (the template renders
// "(no chain)").
func parseClusterChain(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	// The chain is a JSON array of member objects. We don't
	// want to pull in encoding/json for one parse — the
	// template can render a single short string per line,
	// so we just look for hostname-like substrings between
	// quotes. For Phase 2.1 this is sufficient; the
	// canonical chain view is on /admin/ha.
	s := string(raw)
	if s == "[]" || s == "null" {
		return nil
	}
	// Try a relaxed split: each member is {...} — render
	// the whole thing on one line per member.
	var out []string
	depth := 0
	start := -1
	for i, c := range s {
		switch c {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, s[start:i+1])
				start = -1
			}
		}
	}
	if len(out) == 0 {
		// not parseable as {…}… — return the raw value as one line
		return []string{s}
	}
	return out
}

// abbreviateClusterTime returns a short human label for a
// delta in seconds. "12s ago", "5m ago", "3h ago", "2d ago".
func abbreviateClusterTime(deltaSec int64) string {
	if deltaSec < 0 {
		// future — clock skew
		return "in " + intToString(-deltaSec) + "s"
	}
	switch {
	case deltaSec < 60:
		return intToString(deltaSec) + "s ago"
	case deltaSec < 3600:
		return intToString(deltaSec/60) + "m ago"
	case deltaSec < 86400:
		return intToString(deltaSec/3600) + "h ago"
	default:
		return intToString(deltaSec/86400) + "d ago"
	}
}

// extractDSNHost returns the "host:port" substring of a
// postgres DSN. Used by B216 to display "where the primary
// DB is" on the /admin/cluster Database section without
// exposing the password. Examples:
//
//	"postgres://u:p@172.17.0.1:5433/db?sslmode=disable" → "172.17.0.1:5433"
//	"postgres://u:p@/db?host=/var/run/postgresql&..."   → "/db"  (best-effort — unix-socket form is ambiguous)
//	""                                                → ""
//
// For URL-form DSNs (the common case in skygate — see
// SKYGATE_DB_DSN), the parser uses net/url. For the
// libpq keyword form ("host=... port=..." with no
// scheme://) the parser returns "" — the operator
// gets an empty host field and can see the raw DSN on
// /admin/database if they need to. For unix-socket
// DSNs the parser can't reliably separate the socket
// path from the dbname (both look like "/path/segments"),
// so we return the segment between @ and the query
// string — not perfect, but better than nothing.
//
// This is a display-only helper; the actual DSN is
// stored and used as-is by the DB pool.
func extractDSNHost(dsn string) string {
	if dsn == "" {
		return ""
	}
	// Quick reject: no scheme → likely libpq keyword form.
	if !strings.Contains(dsn, "://") {
		return ""
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return ""
	}
	// url.Parse returns:
	//   - URL form  "postgres://u:p@host:5432/db" → Host=host:5432
	//   - Unix-socket "postgres://u:p@/path/db"  → Host="" Path=/path/db
	//
	// For URL form, u.Host is the host:port we want.
	// For unix-socket, u.Host is empty and the path
	// contains the socket dir + dbname together — we
	// return the path as the best-effort display.
	if u.Host != "" {
		return u.Host
	}
	if u.Path != "" {
		return u.Path
	}
	return ""
}

// classifyNodeHealth is the pure helper behind the
// "X of Y online" pill on /admin/cluster. Returns:
//
//   - online: state=ready AND last_seen_at is within
//     OnlineThresholdSec. This matches the B204 HA
//     elector's "3 missed heartbeats → state=failed"
//     decision (heartbeat interval 30s × 3).
//   - stale: state=ready but last_seen_at is BEYOND the
//     threshold. The node is in the "grace window" —
//     the HA chain hasn't flipped it to state=failed
//     yet, but the heartbeat is overdue. The page
//     shows a separate "stale heartbeat" warning pill.
//
// Anything else (state=pending / draining / failed, or
// state=ready with NULL last_seen_at) is offline and
// NOT stale (the stale pill is specifically for the
// in-grace state, not the definitely-offline state).
func classifyNodeHealth(state string, lastSeen sql.NullTime, nowUnix int64) (online, stale bool) {
	if state != "ready" {
		return false, false
	}
	if !lastSeen.Valid {
		// state=ready but never had a heartbeat — not
		// "stale" (never was online to begin with).
		return false, false
	}
	age := nowUnix - lastSeen.Time.Unix()
	// Strict less-than: 89s is online, 90s is the stale
	// boundary. The B204 HA elector flips a node to
	// state=failed after the 3rd missed heartbeat
	// (heartbeat interval 30s × 3 = 90s), so a node
	// that hasn't heartbeated for 90s is one tick away
	// from being marked failed.
	if age < OnlineThresholdSec {
		return true, false
	}
	return false, true
}

// ---------- POST /admin/cluster/node/add (B200) ------------------------
