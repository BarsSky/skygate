package admin

import (
	"database/sql"
	"log"
	"strings"
	"time"

	"skygate/internal/cluster"
	"skygate/internal/db"
)

// clusterNodeOwnership is the projection of one node_owner_map row the cluster
// page needs: who owns the device, and with which tag.
type clusterNodeOwnership struct {
	username string
	tag      string
}

// loadClusterRelayIndex is the set of hosts/IPs that belong to `exit_servers`
// (B359). It is the very same reader the discovery predicate uses
// (cluster.RelayIndexFromDB), so "which nodes are relays" has one answer in the
// product. A failure is logged and treated as "no relays known" — the cluster
// page must not 500 because a secondary table is unreadable.
func loadClusterRelayIndex(d *sql.DB) *cluster.RelayIndex {
	idx, err := cluster.RelayIndexFromDB(d)
	if err != nil {
		log.Printf("cluster-page: exit_servers unavailable, relay classification degraded: %v", err)
		return &cluster.RelayIndex{}
	}
	return idx
}

// loadClusterHealthReasons returns, per cluster_node.id, the `reason` string of
// its most recent `node_health` cluster_audit row — the sentence the B204
// elector wrote when it flipped the row to state=failed ("no heartbeat since
// pending (3× heartbeat interval)"). The event is the only place that reason
// exists: no column carries it and B359 adds no schema.
//
// One query, then a Go-side match on the last N events, because cluster_audit
// has no (action, target) index and the page needs at most the last few.
func loadClusterHealthReasons(d *sql.DB, clusterID string) map[string]string {
	out := map[string]string{}
	rows, err := d.Query(`
		SELECT target_node_id, `+db.ActiveDialect().CastText("detail")+`
		  FROM cluster_audit
		 WHERE cluster_id = $1
		   AND action = 'node_health'
		 ORDER BY id DESC
		 LIMIT 20
	`, clusterID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var target string
		var detail sql.NullString
		if scanErr := rows.Scan(&target, &detail); scanErr != nil {
			continue
		}
		if target == "" {
			continue
		}
		if _, seen := out[target]; seen {
			continue
		}
		out[target] = extractAuditReason(detail.String)
	}
	return out
}

// extractAuditReason pulls the "reason" field out of a cluster_audit detail
// blob without pulling in encoding/json for one field. The elector writes
// `"reason":"…"` with no escaped quotes inside (the reasons are fixed
// sentences), and anything unexpected degrades to "" — a missing sentence is
// rendered as "неизвестно", never as a wrong one.
func extractAuditReason(detail string) string {
	const key = `"reason":"`
	i := strings.Index(detail, key)
	if i < 0 {
		return ""
	}
	rest := detail[i+len(key):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// clusterCredential is the invite row a cluster_node's heartbeat token came from.
// The token IS the node credential (internal/cluster invite.go), so the invite's
// expiry is the credential's expiry — see clusterNodeRow.CredentialExpired.
type clusterCredential struct {
	inviteID  string
	expiresAt time.Time
}

// loadClusterCredentials maps cluster_node.id → the invite that node joined with,
// picking the NEWEST expiry per node because a rotation (fresh invite + re-join)
// binds a second invite to the same node id and leaves the first one in place.
//
// Ordering is done in Go, not in SQL, for the same reason B291 gives everywhere
// else: cluster_invite.expires_at is TIMESTAMPTZ on PostgreSQL and INTEGER/TEXT on
// SQLite, and a mixed-type ORDER BY on SQLite sorts by storage class, not by time.
func loadClusterCredentials(d *sql.DB, clusterID string) map[string]clusterCredential {
	out := map[string]clusterCredential{}
	if d == nil {
		return out
	}
	rows, err := d.Query(`
		SELECT id, used_by_node_id, expires_at
		  FROM cluster_invite
		 WHERE cluster_id = $1
		   AND used_at IS NOT NULL
		   AND used_by_node_id IS NOT NULL
		   AND used_by_node_id <> ''
	`, clusterID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, nodeID string
		var expiresRaw any
		if scanErr := rows.Scan(&id, &nodeID, &expiresRaw); scanErr != nil {
			continue
		}
		exp, ok := db.ParseDBTime(expiresRaw)
		if !ok {
			continue
		}
		if prev, seen := out[nodeID]; seen && !exp.After(prev.expiresAt) {
			continue
		}
		out[nodeID] = clusterCredential{inviteID: id, expiresAt: exp}
	}
	return out
}

// loadClusterOwnership maps lowercased hostname → the node_owner_map row for
// that hostname. Keyed by hostname, not node_id, because cluster_node rows
// created by discovery have a synthetic id ("node-disc-<host>") that only
// matches node_owner_map once the host has actually joined the tailnet and been
// attributed by name. An empty username is skipped so a later row can win.
func loadClusterOwnership(d *sql.DB, clusterID string) map[string]clusterNodeOwnership {
	out := map[string]clusterNodeOwnership{}
	rows, err := d.Query(`
		SELECT o.hostname, o.username, o.tag
		  FROM node_owner_map o
		  JOIN cluster_node n ON LOWER(n.hostname) = LOWER(o.hostname)
		 WHERE n.cluster_id = $1
		   AND o.hostname IS NOT NULL
		   AND o.hostname != ''
	`, clusterID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var host, user, tag string
		if scanErr := rows.Scan(&host, &user, &tag); scanErr != nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(host))
		if key == "" || user == "" {
			continue
		}
		out[key] = clusterNodeOwnership{username: user, tag: tag}
	}
	return out
}
