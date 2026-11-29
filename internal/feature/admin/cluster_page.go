// Package admin — cluster.go owns the /admin/cluster page
// (cluster topology view: see §2 in
// docs/ha.md).
//
// v1.5.0+ / B199 — Phase 2.1 (read-only cluster overview).
//
// Page surface (5 sections):
//
//	1. Cluster summary       — one card per cluster row
//	                            (typically just one: skygate-staging)
//	2. Nodes                 — table of cluster_node rows
//	                            (hostname, tailscale_ip, roles,
//	                             state, joined_at, last_seen_at;
//	                             the "self" row is highlighted)
//	3. Database              — pointer to /admin/database
//	                            (the cluster_database row is owned
//	                            by the DB page; here we just
//	                            show whether it's configured)
//	4. Pending invites       — table of cluster_invite rows
//	                            with status=pending (Phase 2.2
//	                            will add the "Generate invite"
//	                            button; for now read-only)
//	5. Recent cluster audit  — last 20 audit_log rows with
//	                            action LIKE 'cluster.%'
//
// Architectural notes:
//
//   - State is in the cluster_* tables (B195). /admin/cluster
//     is purely a read view — there are no POST handlers in
//     Phase 2.1. The action surface (add node, generate
//     invite, force remove) lands in Phase 2.2 (B200.x).
//
//   - The "self" row in the nodes table is the row whose
//     hostname matches Service.SelfHostname (the same field
//     /admin/ha uses). SelfHostname is wired from
//     cfg.TailscaleHostname in cmd/skygate/main.go.
//
//   - All errors degrade to "show the page with the error
//     in the flash" — a missing or empty cluster is normal
//     first-run state, not a 500.

package admin

import (
	"database/sql"
	"net/http"
	"strings"
	"time"

	"skygate/internal/cluster"
	"skygate/internal/db"
	"skygate/internal/localtime"
)

// ---------- GET /admin/cluster (the page) -----------------------------

// clusterNodeRow is the in-memory shape of one cluster_node
// row, with the JSONB arrays expanded into []string so the
// template doesn't have to know about pg types. The roles
// field is rendered as a row of badge pills; the chain field
// (on cluster) is rendered as a human-readable line per member.
type clusterNodeRow struct {
	ID             string
	ClusterID      string
	Hostname       string
	TailscaleIP    string
	Roles          []string
	State          string
	SkygateVer     string
	JoinedAt       string
	LastSeenAt     string
	IsSelf         bool
	JoinedAgoSec   int64
	LastSeenAgoSec int64

	// B359 — the named reason this row is in its state, and the next action
	// the operator should take. ReasonKey/ActionKey are i18n KEYS resolved by
	// the template (the template may not contain a hardcoded string, B325), and
	// both are always non-empty: "no reason" would be the silent-drop failure
	// L-54 warns about, one page further out.
	//
	// HealthReason is the elector's own sentence about the LAST state change
	// ("no heartbeat since pending (3× heartbeat interval)"), which is a
	// value, not a key — it is the only place that fact exists.
	//
	// ReasonKey == "cluster.reason_failed" means HealthReason is set and the
	// template must render it via `tf`; ReasonKey ==
	// "cluster.reason_failed_unknown" means it is empty and the template
	// renders the plain "unknown" sentence instead.
	ReasonKey    string
	ActionKey    string
	HealthReason string
	// HeartbeatAlive is B402's contradiction made visible: the row says `failed` (the
	// elector's verdict when heartbeats stopped) while `last_seen_at` is CURRENT, so the
	// state is stale rather than the node being dead. Measured live on the operator's
	// installation: state=failed since 2026-10-09, last_seen = the current minute.
	//
	// The page renders a named reason plus a "Mark Ready" button for exactly this
	// combination; the heartbeat path now fixes it by itself, and this field is what
	// tells the operator which of the two happened.
	HeartbeatAlive bool
	// VersionDrift is true when this node reports a build different from the hub's.
	// Before B402 the column could never change after the join, so the drift was
	// invisible even when it was three months old (v1.5.108 vs v1.5.142 live).
	VersionDrift bool
	// B464 — the node credential is the invite token it joined with, and it has an
	// expiry (`cluster_invite.expires_at`). That expiry bounds the JOIN, not the
	// heartbeat (see internal/cluster join.go step 2b for why enforcing it on the
	// heartbeat would 401 every standby 24 h after it joined), so a live node can
	// carry a token that expired weeks ago. Live case: the standby's token expired
	// 2026-10-10 and it was still heartbeating on 2026-11-12. The fact is reported
	// instead of being either silently tolerated or silently enforced.
	CredentialInviteID string
	CredentialExpired  bool
	CredentialAgeDays  int64
	OwnedBy            string // node_owner_map.username when a row exists — the panel-only path must record ownership
	OwnedTag           string // node_owner_map.tag for that row
	ForeignRow         bool   // true when the hostname/IP belongs to a relay (exit_servers / tag:exit-node): the row is not a skygate host
}

// clusterInviteRow is one cluster_invite row (Phase 2.2 will
// add the form to create these; for now we just render the
// pending ones so the operator can see who's been invited).
type clusterInviteRow struct {
	ID             string
	ClusterID      string
	Role           string
	TargetHostname string
	IssuedAt       string
	ExpiresAt      string
	IssuedAgoSec   int64
	ExpiresInSec   int64
	Status         string
}

// clusterAuditEvent is one row of the "Last 20 cluster events"
// table. Decoupled from the audit_log row shape so the
// template doesn't need to know the column names.
type clusterAuditEvent struct {
	WhenUnix int64
	Actor    string
	Action   string
	Detail   string
}

// clusterPageData is the shape the template consumes. It pulls
// together all 5 sections in one struct so the template
// doesn't re-fetch.
type clusterPageData struct {
	// 1. Cluster summary
	ClusterID   string
	ClusterName string
	// SelfHostname is the host name of THIS skygate
	// instance (from Service.SelfHostname, wired from
	// cfg.TailscaleHostname at boot). The template uses
	// it for the "cannot remove self" hint in the per-row
	// node Remove button.
	SelfHostname string
	ClusterChain []string // human-readable lines (one per member if any)
	HasCluster   bool

	// 2. Nodes
	Nodes       []clusterNodeRow
	NodeCount   int
	StateCounts map[string]int // "ready" → 2, "pending" → 1, etc.
	// OnlineCount is the subset of Nodes that are state=ready
	// AND have last_seen_at within OnlineThresholdSec. B216
	// adds this so the operator sees "3 of 4 nodes online"
	// at a glance (matches /admin/ha's "Self role" badge
	// logic and the HA elector's stale-failover threshold).
	OnlineCount   int
	OfflineCount  int
	HasStaleNodes bool // any state=ready with last_seen > threshold (network blip recovery)

	// 3. Database (pointer)
	DBConfigured bool
	DBPrimary    string
	DBReplicas   []string // cluster_database.replica_node_ids (parsed from PG array)
	DBReplicaCnt int
	DBDSNHost    string // host extracted from current_dsn for "where the primary DB is" display
	DBSSLMode    string
	HasReplicas  bool

	// 4. Pending invites
	Invites     []clusterInviteRow
	InviteCount int

	// 4b. Onboarding artifact (B342, RR-15 option a). Non-nil only on the ONE
	// render that follows POST /admin/cluster/onboard: the parked payload is
	// consumed here, so a refresh shows nothing and a credential cannot linger
	// in a URL or a browser history entry.
	Onboard *ClusterOnboardView
	// OnboardHostname prefills the form after a failed attempt so the operator
	// does not retype it.
	OnboardHostname string

	// 5. Recent cluster audit
	RecentEvents []clusterAuditEvent

	// Flash
	FlashSuccess string
	FlashError   string
}

// OnlineThresholdSec is the staleness threshold used by
// clusterPageData.OnlineCount. A node is "online" if it
// has a fresh last_seen_at (within this many seconds).
//
// 90s matches the B204 HA elector's "3 missed heartbeats
// → state=failed" decision (heartbeat interval 30s × 3).
// Using the same threshold keeps the on-page online count
// consistent with what the HA chain thinks.
const OnlineThresholdSec = 90

// GetAdminCluster renders the /admin/cluster page.
func (s *Service) GetAdminCluster(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	data := s.collectClusterPageData(r)
	s.Backend.RenderWithLayout(w, r, "admin/cluster.html", c, map[string]any{
		"Data": data,
	})
}

// collectClusterPageData reads the cluster_* tables and the
// last 20 cluster.* audit events. All errors degrade to
// "show the page with the error in the flash".
func (s *Service) collectClusterPageData(r *http.Request) *clusterPageData {
	data := &clusterPageData{
		FlashSuccess: r.URL.Query().Get("ok"),
		FlashError:   r.URL.Query().Get("err"),
		SelfHostname: s.SelfHostname,
		StateCounts:  map[string]int{},
	}
	// B342: the onboarding artifact is rendered exactly once. `?boot=<opaque>`
	// names a payload parked by POST /admin/cluster/onboard; consuming it here
	// is what makes the page the only place the credentials ever appear.
	if boot := strings.TrimSpace(r.URL.Query().Get("boot")); boot != "" {
		data.Onboard = s.consumeClusterOnboard(boot)
	}
	data.OnboardHostname = strings.TrimSpace(r.URL.Query().Get("hostname"))
	if data.OnboardHostname != "" && !isSafeNodeName(data.OnboardHostname) {
		data.OnboardHostname = ""
	}

	// 1. Cluster — for now we read the single "skygate-staging"
	// cluster (B195 hard-coded the id; Phase 2.2 will let the
	// operator switch clusters). We tolerate the "no cluster"
	// state (not configured yet) without erroring.
	clusterID := "skygate-staging"
	if row := s.dbc().QueryRowContext(r.Context(),
		`SELECT id, name, chain FROM cluster WHERE id = $1`, clusterID,
	); row != nil {
		var name string
		var chainJSON []byte
		if err := row.Scan(&clusterID, &name, &chainJSON); err == nil {
			data.HasCluster = true
			data.ClusterID = clusterID
			data.ClusterName = name
			data.ClusterChain = parseClusterChain(chainJSON)
		} else if err != sql.ErrNoRows {
			data.FlashError = "load cluster: " + err.Error()
		}
	}

	// 2. Nodes — read all cluster_node rows for this cluster,
	// sorted by hostname. The "self" row is highlighted.
	// B216: also compute the OnlineCount / OfflineCount
	// summary that the new "X of Y online" pill in the
	// Nodes section uses. A node is online if state=ready
	// AND last_seen_at is within OnlineThresholdSec. This
	// matches the HA elector's stale-failover threshold so
	// the page and the HA chain agree.
	//
	// B359: the same pass asks two more questions per row — "is this row
	// actually a relay rather than a skygate host?" (the exit_servers /
	// tag:exit-node fact that the discovery predicate now uses to refuse
	// adoption, asked of rows that were inserted before that predicate
	// existed) and "what does node_owner_map say about it?" (the ownership
	// the manual runbook used to require an INSERT for). Both are batched:
	// one query for the relays, one for the ownership rows, one for the last
	// health reasons.
	relayIndex := loadClusterRelayIndex(s.dbc())
	healthReasons := loadClusterHealthReasons(s.dbc(), clusterID)
	ownedByHost := loadClusterOwnership(s.dbc(), clusterID)
	// B464: one batched query for the node credentials (see clusterNodeRow's
	// CredentialExpired). Small: one row per join/rotation, not per heartbeat.
	credentials := loadClusterCredentials(s.dbc(), clusterID)
	rows, err := s.dbc().QueryContext(r.Context(), `
		SELECT id, cluster_id, hostname, COALESCE(tailscale_ip, ''),
		       roles, state, COALESCE(skygate_version, ''),
		       joined_at, last_seen_at
		  FROM cluster_node
		 WHERE cluster_id = $1
		 ORDER BY hostname
	`, clusterID)
	if err == nil {
		defer rows.Close()
		now := time.Now().Unix()
		for rows.Next() {
			var n clusterNodeRow
			var rolesStr string
			// B291: decode the timestamps through db.ParseDBTime instead of
			// scanning straight into sql.NullTime — on SQLite one column can hold
			// INTEGER unix seconds, an RFC3339 string, or Go's time.Time String()
			// form, and NullTime refuses the last one, which silently dropped the
			// row from this page.
			var joinedRaw, lastSeenRaw any
			if err := rows.Scan(&n.ID, &n.ClusterID, &n.Hostname, &n.TailscaleIP,
				&rolesStr, &n.State, &n.SkygateVer,
				&joinedRaw, &lastSeenRaw); err != nil {
				continue
			}
			var joinedAt, lastSeenAt sql.NullTime
			if ts, ok := db.ParseDBTime(joinedRaw); ok {
				joinedAt = sql.NullTime{Time: ts, Valid: true}
			}
			if ts, ok := db.ParseDBTime(lastSeenRaw); ok {
				lastSeenAt = sql.NullTime{Time: ts, Valid: true}
			}
			// roles is TEXT[] in PG but pgx scans it as a
			// "{role1,role2}" literal. Parse the braces.
			n.Roles = parsePGTextArray(rolesStr)
			if joinedAt.Valid {
				n.JoinedAt = localtime.FormatSeconds(joinedAt.Time)
				n.JoinedAgoSec = now - joinedAt.Time.Unix()
			} else {
				n.JoinedAt = "—"
			}
			if lastSeenAt.Valid {
				n.LastSeenAt = localtime.FormatSeconds(lastSeenAt.Time)
				n.LastSeenAgoSec = now - lastSeenAt.Time.Unix()
			} else {
				n.LastSeenAt = "—"
			}
			n.IsSelf = (n.Hostname == s.SelfHostname)
			// B359: name the reason and the next action. The relay fact is
			// checked for EVERY row (not only rows discovery touched), so the
			// three pre-B359 junk rows — which the new predicate can no longer
			// re-discover, and would therefore never be re-classified — are
			// flagged as "not a skygate host" right where the operator needs
			// to see it.
			own := ownedByHost[strings.ToLower(n.Hostname)]
			n.OwnedBy = own.username
			n.OwnedTag = own.tag
			isRelayRow := relayIndex.IsRelay(n.Hostname, n.TailscaleIP) || own.tag == "tag:exit-node"
			n.ForeignRow = isRelayRow
			n.HealthReason = healthReasons[n.ID]
			// B402: a heartbeat newer than the staleness window contradicts `failed`.
			// OnlineThresholdSec is the same 90 s the elector uses (30 s interval × 3
			// missed), so the page applies the elector's own rule instead of inventing a
			// second number.
			if n.State == cluster.NodeStateFailed && lastSeenAt.Valid &&
				now-lastSeenAt.Time.Unix() <= OnlineThresholdSec {
				n.HeartbeatAlive = true
			}
			if hub := strings.TrimSpace(s.BuildVersion); hub != "" && strings.TrimSpace(n.SkygateVer) != "" && !sameBuild(n.SkygateVer, hub) {
				n.VersionDrift = true
			}
			// B464: the credential's age. Only the fact, never a state change — the
			// heartbeat keeps working, and the operator decides when to rotate.
			if cred, ok := credentials[n.ID]; ok {
				n.CredentialInviteID = cred.inviteID
				if !cred.expiresAt.IsZero() && cred.expiresAt.Before(time.Unix(now, 0)) {
					n.CredentialExpired = true
					n.CredentialAgeDays = int64(time.Unix(now, 0).Sub(cred.expiresAt).Hours() / 24)
				}
			}
			n.ReasonKey, n.ActionKey = clusterNodeReasonAndNext(n, isRelayRow, own.username)
			// B216: online/offline count. "Stale" means
			// state=ready but last_seen beyond the
			// threshold — the node hasn't been flipped
			// to failed yet but the heartbeat is overdue.
			online, stale := classifyNodeHealth(n.State, lastSeenAt, now)
			if online {
				data.OnlineCount++
			} else {
				data.OfflineCount++
				if stale {
					data.HasStaleNodes = true
				}
			}
			data.StateCounts[n.State]++
			data.Nodes = append(data.Nodes, n)
		}
		data.NodeCount = len(data.Nodes)
	} else {
		data.FlashError = "load nodes: " + err.Error()
	}

	// 3. Database — read cluster_database. The full editor is
	// on /admin/database; here we just show whether a row
	// exists (and which node is the primary + replicas +
	// where the DSN points).
	// B216: added replica_node_ids + dsn host extraction
	// so the operator sees "Primary: agent, Replicas: [svi-1,
	// svi-2], DSN: postgres://...@svi-1:5432/..." without
	// clicking through to /admin/database.
	if row := s.dbc().QueryRowContext(r.Context(),
		`SELECT primary_node_id, replica_node_ids, current_dsn, COALESCE(sslmode, '')
		   FROM cluster_database WHERE id = $1`,
		clusterID,
	); row != nil {
		var primary sql.NullString
		var replicasStr, dsn, sslmode string
		if err := row.Scan(&primary, &replicasStr, &dsn, &sslmode); err == nil {
			data.DBConfigured = true
			if primary.Valid {
				data.DBPrimary = primary.String
			}
			data.DBReplicas = parsePGTextArray(replicasStr)
			data.DBReplicaCnt = len(data.DBReplicas)
			data.HasReplicas = data.DBReplicaCnt > 0
			data.DBSSLMode = sslmode
			// Extract host:between-@and-:from current_dsn
			// (e.g. "postgres://u:p@172.17.0.1:5433/d" → "172.17.0.1:5433").
			// We use a permissive regex; if the DSN is
			// malformed we just leave DBDSNHost empty.
			data.DBDSNHost = extractDSNHost(dsn)
		} else if err != sql.ErrNoRows {
			// not fatal — just means the DB section shows
			// "not configured" without an error badge
		}
	}

	// 4. Pending invites — read cluster_invite rows that are
	// still pending and not expired. Phase 2.2 will add the
	// "Generate invite" form.
	//
	// B291: the expiry filter runs in Go, not in SQL. On
	// PostgreSQL `expires_at > NOW()` is a plain timestamptz
	// comparison, but SQLite has no NOW() at all (the query
	// errored with `no such function: NOW`) and its
	// cluster_invite.issued_at / expires_at are INTEGER
	// columns that hold either Unix seconds or a TEXT
	// timestamp depending on how the row was written — no
	// single SQL comparison is correct for both shapes.
	// db.ParseDBTime decodes whatever the driver returned and
	// the comparison happens on real time.Time values.
	invRows, err := s.dbc().QueryContext(r.Context(), `
		SELECT id, cluster_id, role, target_hostname,
		       issued_at, expires_at, status
		  FROM cluster_invite
		 WHERE cluster_id = $1
		   AND status = 'pending'
		 ORDER BY issued_at DESC
	`, clusterID)
	if err == nil {
		defer invRows.Close()
		now := time.Now()
		for invRows.Next() {
			var inv clusterInviteRow
			var issuedRaw, expiresRaw any
			if err := invRows.Scan(&inv.ID, &inv.ClusterID, &inv.Role,
				&inv.TargetHostname, &issuedRaw, &expiresRaw, &inv.Status); err != nil {
				continue
			}
			issuedAt, iok := db.ParseDBTime(issuedRaw)
			expiresAt, eok := db.ParseDBTime(expiresRaw)
			// An unreadable timestamp must not be rendered as
			// 1970 — but a pending invite whose expiry we cannot
			// decode is still actionable, so only a decodable,
			// already-past expiry is filtered out.
			if eok && !expiresAt.After(now) {
				continue
			}
			if iok {
				inv.IssuedAt = localtime.FormatSeconds(issuedAt)
				inv.IssuedAgoSec = int64(now.Sub(issuedAt).Seconds())
			}
			if eok {
				inv.ExpiresAt = localtime.FormatSeconds(expiresAt)
				inv.ExpiresInSec = int64(expiresAt.Sub(now).Seconds())
			}
			data.Invites = append(data.Invites, inv)
		}
		data.InviteCount = len(data.Invites)
	} else {
		data.FlashError = "load invites: " + err.Error()
	}

	// 5. Recent cluster audit (last 20) — B216: read from
	// cluster_audit (B195+ dedicated table for cluster
	// events) instead of audit_log with LIKE 'cluster.%'.
	// The pre-B216 query was a no-op because cluster events
	// never used a "cluster." action prefix (the B195 spec
	// uses "node_init" / "node_join" / "node_drain" /
	// "node_leave" / "node_health" / "failover_recommend" /
	// "node_failover" / "node_drill" — none prefixed with
	// "cluster."). The result was an empty events table
	// on /admin/cluster even though the same events were
	// visible on /admin/ha (which queries cluster_audit
	// directly with the 8-action IN list).
	//
	// The 8 actions below are the same set /admin/ha
	// uses — keeping the two pages consistent. The
	// template renders them as colored badges (info for
	// init/join, warning for drain, secondary for leave,
	// default <code> for the other four) — see
	// cluster.html section 5.
	if aRows, err := s.dbc().QueryContext(r.Context(), `
		SELECT id,
		       created_at,
		       actor,
		       action,
		       `+db.ActiveDialect().CastText("detail")+`
		  FROM cluster_audit
		 WHERE action IN ('node_health', 'failover_recommend', 'node_failover', 'node_drill',
		                  'node_init', 'node_join', 'node_drain', 'node_leave',
		                  'node_approve')
		 ORDER BY id DESC
		 LIMIT 20
	`); err == nil {
		defer aRows.Close()
		for aRows.Next() {
			var ev clusterAuditEvent
			// B291: created_at is TIMESTAMPTZ on PostgreSQL and
			// INTEGER (DEFAULT CURRENT_TIMESTAMP → the TEXT form
			// "2006-01-02 15:04:05") on SQLite, so decode it
			// through db.ParseDBTime instead of extract(epoch …),
			// which SQLite does not have.
			var createdRaw any
			var detail sql.NullString
			if err := aRows.Scan(new(int64), &createdRaw, &ev.Actor, &ev.Action, &detail); err != nil {
				continue
			}
			ev.Detail = detail.String
			if ts, ok := db.ParseDBTime(createdRaw); ok {
				ev.WhenUnix = ts.Unix()
			}
			data.RecentEvents = append(data.RecentEvents, ev)
		}
	} else {
		// non-fatal — just shows "no events" instead of error
	}

	return data
}

// ---------- Pure helpers (testable without DB) ------------------------
