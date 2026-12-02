// Package db — exit_servers helpers.
//
// Этап 10 part 5 (2026-07-12). The exit_servers table holds the
// admin-curated list of nodes that skygate treats as exit-nodes —
// distinct from "nodes that the autoupdater discovered via
// headscale". Before this file, the 6 raw SQL strings were duplicated
// across internal/handlers/admin_exit_nodes.go (4 strings),
// internal/handlers/exit_rules_sync.go (1), and
// internal/handlers/exit_rules.go (1) — plus a dead constant
// (qSelectEnabledExitServers) in queries.go that referenced a
// non-existent `name` column.
//
// The helpers are split by intent (read / write / discover) so each
// call site reads like a description of the operation rather than a
// raw SQL string. The shape matches the production migration
// (migrations.go migrateV020 + v0.24 + v0.26):
//
//   id            INTEGER PRIMARY KEY AUTOINCREMENT
//   node_id       TEXT NOT NULL UNIQUE
//   hostname      TEXT NOT NULL
//   tailscale_ip  TEXT NOT NULL DEFAULT ''
//   ssh_target    TEXT NOT NULL DEFAULT ''     v0.24
//   ssh_key_path  TEXT NOT NULL DEFAULT ''     v0.24
//   description   TEXT DEFAULT ''              (nullable in old schemas)
//   enabled       INTEGER NOT NULL DEFAULT 1
//   accept_routes INTEGER NOT NULL DEFAULT 0   v0.26
//   created_at    INTEGER DEFAULT (strftime('%s','now'))
//
// BUG FIX in passing: the inline `SELECT name FROM exit_servers WHERE
// enabled=1` query in exit_rules.go:319 referenced a column that
// never existed in any migration (the table has `hostname`). The
// result was discarded (`serverRows, _ := a.DB.Query(...)`) so the
// dashboard silently missed every real exit server's hostname. The
// new ListEnabledExitServerHostnames helper queries the right column
// and is wired into the same call site.
//
// Write helpers accept a small dbExec interface so callers can pass
// either *sql.DB or *sql.Tx. The current call sites all use *sql.DB
// (the writes happen on user-driven form posts, not in a tx), but
// keeping the door open matches the pattern set by node_owner_map.go.

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrExitServerNotFound is returned by SetExitServerAcceptRoutes
// (v1.4.0 B140) when the UPDATE matches 0 rows — i.e. the
// node_id was deleted concurrently, or the URL was forged. The
// handler maps this to a 404 + "exit node not found" error.
// The "not found" error pattern matches the existing
// ErrUserNotFound (used in users.go + portal_users.go).
var ErrExitServerNotFound = errors.New("exit_servers row not found")

// ExitServer is the typed view of one row in exit_servers. It is
// the in-memory shape used by both the admin /admin/exit-nodes page
// (where it gets enriched with routes / online state from headscale)
// and the dashboard's per-exit-node load panel.
//
// AcceptRoutes uses the tri-state encoding documented in
// migrations_v0.26.go: -1 = false, 0 = unset, 1 = true. The DB column
// is INTEGER; we expose it as int (not bool) so the unset case is
// preserved through the helper boundary.
type ExitServer struct {
	ID          int64
	NodeID      string
	Hostname    string
	TailscaleIP string
	SSHTarget   string
	SSHKeyPath  string
	// SSHPort is the per-row non-default SSH port (added in
	// v0.33.1.33 B85). The B81 auto-fallback builds
	// "root@<tailscale_ip>:<ssh_port>" when this is non-empty
	// (the SetAdvertisedRoutes helper parses user@host:port
	// syntax and emits `ssh -p <port>`). Empty = port 22
	// (the v0.33.1.29 / v0.33.1.32 default).
	SSHPort      string
	Description  string
	Enabled      bool
	AcceptRoutes int
	// IPv6Uplink is the B538 tri-state verdict about this relay's IPv6 uplink
	// (RelayIPv6Unknown = -1, RelayIPv6No = 0, RelayIPv6Yes = 1). It is written by
	// the exit-node monitor, which probes the host over the same transport the route
	// sync uses; /admin/exit-nodes reads it so the page never ssh-es on render.
	//
	// A relay with RelayIPv6No must not advertise `::/0`: it has no v6 default route
	// to forward into, so every client's IPv6 would enter the tunnel and die there
	// (live: the 5G phone that «работает всё, кроме Instagram»).
	IPv6Uplink int
}

// ListExitServers returns every row in exit_servers, ordered by
// hostname. The /admin/exit-nodes page is the only caller; it then
// enriches the rows with headscale's view (routes, online) by
// matching on node_id. The query uses COALESCE on description so
// legacy rows with NULL description don't break the Scan.
func ListExitServers(d *sql.DB) ([]ExitServer, error) {
	rows, err := d.Query(qSelectAllExitServers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExitServer{}
	for rows.Next() {
		var e ExitServer
		var enabled int
		if err := rows.Scan(
			&e.ID, &e.NodeID, &e.Hostname, &e.TailscaleIP,
			&e.SSHTarget, &e.SSHKeyPath, &e.SSHPort,
			&enabled, &e.Description, &e.AcceptRoutes,
			&e.IPv6Uplink,
		); err != nil {
			return nil, err
		}
		e.Enabled = enabled != 0
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListEnabledExitServerHostnames returns the hostnames of every
// enabled exit server. Used by the dashboard's per-exit-node load
// panel to add known exit-server names to the set of node names
// already pulled from device_rules.
//
// Replaces the inline `SELECT name FROM exit_servers WHERE enabled=1`
// query at exit_rules.go:319. That query referenced a `name` column
// that has never existed in any migration (the table has `hostname`)
// — the result was being silently dropped, so the dashboard never
// showed admin-curated exit-nodes that had no device_rules. After
// this refactor the dashboard sees the full set.
//
// Empty slice (not nil) when no rows match.
func ListEnabledExitServerHostnames(d *sql.DB) ([]string, error) {
	rows, err := d.Query(
		`SELECT hostname FROM exit_servers WHERE enabled = 1 ORDER BY hostname`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// LookupExitServerHostname returns the hostname of the exit_servers
// row whose node_id matches, or "" if no row exists. Used by
// the telegram /defaultexitnode command to render a friendly
// "current default is X" reply without a headscale call (the
// hostname is right there in the table).
//
// 2026-07-13: Этап 11 part 2a. Returns "" (not sql.ErrNoRows) for
// the "row gone" case so the caller can use a single empty-string
// check ("if hostname != \"\"") to distinguish "row exists" from
// "row missing or empty hostname" — both of which mean "no
// friendly name to show, fall back to the node_id".
func LookupExitServerHostname(d *sql.DB, nodeID string) (string, error) {
	var h string
	err := d.QueryRow(
		`SELECT COALESCE(hostname, '') FROM exit_servers WHERE node_id = $1`,
		nodeID,
	).Scan(&h)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return h, err
}

// LookupExitServerAcceptRoutes returns the AcceptRoutes preference
// stored on the exit_servers row whose hostname matches. The value
// uses the tri-state encoding (-1 / 0 / 1) documented in
// migrations_v0.26.go and exit_rules_sync.go's lookupAcceptRoutes.
//
// Returns (0, nil) when no row matches — the "unset" case is the
// safe default for SSH-driven `tailscale set --accept-routes` so
// returning 0 is both the natural fallback and matches the
// pre-refactor behaviour of lookupAcceptRoutes. Callers can ignore
// the error and treat it as "not configured".
func LookupExitServerAcceptRoutes(d *sql.DB, hostname string) (int, error) {
	var accept int
	err := d.QueryRow(qSelectAcceptRoutesByHost, hostname).Scan(&accept)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return accept, nil
}

// ExitServerSSH is the per-exit-node SSH target + key path, sourced
// from exit_servers.ssh_target / ssh_key_path. 2026-08-04 v0.33.1:
// the previous sync code used a hard-coded `/home/admin/.ssh/config`
// (the legacy /home/admin operator layout) which silently failed in
// the dockerised skygate where no /home/admin/ exists — the
// headscale approve-routes step still succeeded, so the operator
// saw "ok approved=N" while the actual tailscaled on the relay was
// never re-configured. The fix reads the per-row config from the DB
// (with a Config-level default key path as the fallback) and routes
// the SSH target through the explicit `user@host:port` value.
type ExitServerSSH struct {
	// Target is the SSH target in `user@host[:port]` form (the value
	// from exit_servers.ssh_target). Empty when the row is missing or
	// the operator hasn't customised it; callers fall back to the
	// node's headscale hostname.
	Target string
	// KeyPath is the absolute path to the private key inside the
	// skygate container (the value from exit_servers.ssh_key_path).
	// Empty when the row is missing; callers fall back to the
	// Config.SSHKeyPath / SKYGATE_EXIT_SSH_KEY default.
	KeyPath string
}

// LookupExitServerSSH returns the per-exit-node SSH target + key path.
// Both fields are returned as "" (the "unset" fallback) when no row
// matches — the caller decides the global default for the empty case.
// Errors are returned for actual DB failures; sql.ErrNoRows is folded
// to ("", "") to keep the call site a one-liner.
func LookupExitServerSSH(d *sql.DB, hostname string) (ExitServerSSH, error) {
	var out ExitServerSSH
	err := d.QueryRow(qSelectExitServerSSH, hostname).Scan(&out.Target, &out.KeyPath)
	if err == sql.ErrNoRows {
		return ExitServerSSH{}, nil
	}
	if err != nil {
		return ExitServerSSH{}, err
	}
	return out, nil
}

// LookupExitServerSSHTarget returns the SSH target that the next
// SetAdvertisedRoutes call will use for the given exit-server
// hostname, applying the v0.33.1.29 B81 fallback chain:
//
//  1. exit_servers.ssh_target (operator override — non-default port,
//     custom user, public IP, etc.). The most common case is
//     "root@karolina.example.com:18022" on the live VM.
//
//  2. "root@<tailscale_ip>" or "root@<tailscale_ip>:<ssh_port>"
//     (B81 + B85: the auto-fallback). When the operator hasn't set
//     an override, the helper builds "root@<tailscale_ip>" from
//     the tailscale_ip column populated by ensureExitServers. The
//     Tailscale IP is always reachable from the skygate host
//     (they're in the same headscale network by definition) — no
//     public IP, no DNS, no firewall holes required. This is
//     the v0.33.1.29 fix for the
//     "ssh root@<firewalled-public-ip>:22: Operation timed out"
//     failure mode where operators had set ssh_target to a
//     public IP that wasn't actually open on port 22.
//
//     v0.33.1.30 B82 follow-up: the tailscale_ip column can
//     contain a comma-joined list of headscale IP addresses
//     (IPv4 + IPv6) — e.g. "100.64.0.3,fd7a:115c:a1e0::3". The
//     `ssh` CLI doesn't parse a comma in the target, so the
//     helper takes the first IP from the list (typically the
//     IPv4 address — headscale's API returns IPv4 first). The
//     raw tailscale_ip column is unchanged so the
//     /admin/exit-nodes table can still show the full list
//     for diagnostic purposes.
//
//     v0.33.1.33 B85 follow-up: the operator may have set
//     exit_servers.ssh_port to a non-default port (the design
//     intent: use Tailscale, AND remember the exit-node may
//     have sshd on 2222 / 8022 / etc., not 22). When ssh_port
//     is set, the auto-fallback is "root@<tailscale_ip>:<port>"
//     — the SetAdvertisedRoutes helper at
//     internal/headscale/routes.go:222-230 already parses the
//     "user@host:port" syntax into target + -p <port> for the
//     ssh command, so this just slots in. Empty ssh_port =
//     no port suffix (preserves the v0.33.1.29/v0.33.1.32
//     behaviour for operators who don't need a non-default
//     port).
//
//  3. "" (no SSH target available). The caller must surface a
//     clear "no ssh_target, no tailscale_ip — set one in
//     /admin/exit-nodes" error instead of falling back to
//     nodeHostname (which doesn't resolve for typical exit-nodes
//     and produced a "Could not resolve hostname relay-N" error
//     in the v0.33.1 era).
//
// Errors are returned for actual DB failures; sql.ErrNoRows is folded
// to ("", nil) so a missing row gives the same "no target" answer as
// a row with all fields empty (and the caller can decide whether to
// hard-fail or carry on with the global nodeHostname fallback).
//
// The legacy fallback to nodeHostname is intentionally NOT done here —
// it belongs in the caller's SetAdvertisedRoutes function (where it
// still exists for the "no exit_servers row at all" case), not in
// this helper (which is a per-row resolver). Keeping the two
// fallback chains separate means an exit-server with a row in
// `exit_servers` and an empty ssh_target column does NOT silently
// fall through to a DNS lookup that will fail in most setups.
func LookupExitServerSSHTarget(d *sql.DB, hostname string) (string, error) {
	var sshTarget, tailscaleIP, sshPort string
	err := d.QueryRow(qSelectExitServerSSHTarget, hostname).Scan(&sshTarget, &tailscaleIP, &sshPort)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sshTarget = strings.TrimSpace(sshTarget)
	if sshTarget != "" {
		return sshTarget, nil
	}
	tailscaleIP = strings.TrimSpace(tailscaleIP)
	if tailscaleIP == "" {
		return "", nil
	}
	// tailscale_ip is stored as a comma-joined list of
	// headscale IP addresses (IPv4 + IPv6) by
	// ensureExitServers. Take the first IPv4 — the `ssh`
	// CLI doesn't parse a comma in the target, and
	// headscale's IPAddresses array returns IPv4 first.
	// The raw column stays untouched for the
	// /admin/exit-nodes table render.
	tailscaleIP = FirstTailscaleIP(tailscaleIP)
	if tailscaleIP == "" {
		return "", nil
	}
	// v0.33.1.33 B85: append the per-row SSH port when set.
	// sshPort comes from exit_servers.ssh_port (added in
	// migrateV053). Empty = no port suffix (the `ssh` CLI
	// defaults to port 22 in that case, which is the
	// v0.33.1.29 behaviour). Non-empty = the operator has
	// chosen a non-default port for this exit-node; the
	// SetAdvertisedRoutes helper parses "user@host:port" and
	// emits `ssh -p <port> ...` (see routes.go:222-230).
	sshPort = strings.TrimSpace(sshPort)
	if sshPort != "" {
		return "root@" + tailscaleIP + ":" + sshPort, nil
	}
	return "root@" + tailscaleIP, nil
}

// TailscaleSSHTargetFor builds the TAILNET ssh target of one exit server:
// "root@<first tailscale IPv4>[:<ssh_port>]", or "" when the row has no
// `tailscale_ip` yet.
//
// B352.2 (2026-10-05) — this exists because the "Use Tailscale IP" button needed it
// and could not use LookupExitServerSSHTarget: that helper is the SYNC path's
// "effective target" resolver and returns an operator-set `ssh_target` FIRST (correct
// there — an explicit target must win), so calling it from the button returned the very
// value the button is supposed to replace. Live: emilia's `ssh_target` was a public IP
// that is geo-blocked from the deployment, the button answered
// «SSH target set to Tailscale IP: root@213.176.92.205» (its own old value) and wrote it
// back, and the row was unchanged.
//
// The two resolvers are deliberately separate: one answers "where will the sync
// connect?", the other "what is this relay's tailnet address?". The first prefers the
// operator, the second ignores `ssh_target` on purpose.
func TailscaleSSHTargetFor(d *sql.DB, hostname string) (string, error) {
	if d == nil {
		return "", nil
	}
	var tailscaleIP, sshPort string
	err := d.QueryRow(`SELECT COALESCE(tailscale_ip, ''), COALESCE(ssh_port, '') FROM exit_servers WHERE hostname = $1`,
		hostname).Scan(&tailscaleIP, &sshPort)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	ip := FirstTailscaleIP(strings.TrimSpace(tailscaleIP))
	if ip == "" {
		return "", nil
	}
	if p := strings.TrimSpace(sshPort); p != "" {
		return "root@" + ip + ":" + p, nil
	}
	return "root@" + ip, nil
}

// FirstTailscaleIP picks the address the SSH target can actually use out of the
// comma-joined `tailscale_ip` column (headscale returns IPv4 + IPv6, e.g.
// "100.64.0.1,fd7a:115c:a1e0::1").
//
// IPv4 wins because the literal is spliced into an `ssh` argument as
// `root@<ip>` — a bare IPv6 literal needs bracket syntax and ssh would mis-parse
// it. When the list carries only IPv6 the first entry is returned anyway (the
// caller may still bracket it), and an empty/all-blank list returns "".
//
// B292 (2026-09-23): extracted from LookupExitServerSSHTarget so the sync path
// can apply the SAME rule to the addresses headscale reports live, not only to
// the ones the discovery pass happened to store.
func FirstTailscaleIP(csv string) string {
	parts := strings.Split(csv, ",")
	first := ""
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if first == "" {
			first = p
		}
		if strings.Contains(p, ".") {
			return p
		}
	}
	return first
}

// SetExitServerTailscaleIPIfEmpty stores the address headscale reports for a
// relay when the row's tailscale_ip column is still empty (B292).
//
// WHY: exit_servers rows are created by INSERT OR IGNORE
// (InsertIgnoreExitServerOnDiscovery), so a row that was added by hand — or by a
// discovery pass that ran before headscale reported addresses — keeps an empty
// tailscale_ip FOREVER. The B81 fallback chain (ssh_target → root@<tailscale_ip>
// → "") then resolves to "", the sync falls back to the bare node name, and ssh
// dies with "Could not resolve hostname <node>" while /admin/exit-nodes happily
// displays the relay's Tailscale IP (read from headscale). That disagreement is
// the live `aro` report this function closes.
//
// The UPDATE is deliberately conditional: an address the operator (or a previous
// pass) already stored is never overwritten — a relay can legitimately be reached
// on a different address than the one headscale reports.
func SetExitServerTailscaleIPIfEmpty(d dbExec, hostname, ip string) error {
	h := strings.TrimSpace(hostname)
	v := strings.TrimSpace(ip)
	if h == "" || v == "" {
		return nil
	}
	_, err := d.Exec(`
		UPDATE exit_servers
		   SET tailscale_ip = $1
		 WHERE hostname = $2
		   AND (tailscale_ip IS NULL OR TRIM(tailscale_ip) = '')
	`, v, h)
	return err
}

// UpsertExitServer inserts a new row or replaces the existing one
// for nodeID. Used by /admin/exit-nodes add/edit form. The
// INSERT ... ON CONFLICT(node_id) DO UPDATE pattern means a re-add
// of the same node_id is treated as an update (hostname, ssh_target,
// ssh_key_path, description, accept_routes are all overwritten) —
// the admin's intent is "this is the new state for this node".
//
// v0.33.1.33 B85: also takes a per-row sshPort. The B81
// auto-fallback in LookupExitServerSSHTarget reads this
// column and appends ":<port>" to "root@<tailscale_ip>"
// when set. Empty sshPort = no port suffix (port 22 default,
// the v0.33.1.29 / v0.33.1.32 behaviour).
//
// We pass tailscale_ip as empty (the form doesn't expose it; the
// discovery path sets it later). If the form ever exposes
// tailscale_ip, this helper is the one place to widen.
//
// accept_routes uses the same -1/0/1 tri-state.
func UpsertExitServer(d dbExec, nodeID, hostname, sshTarget, sshKeyPath, description, sshPort string, acceptRoutes int) error {
	_, err := d.Exec(
		qInsertOrReplaceExitServer,
		nodeID, hostname, sshTarget, sshKeyPath, description, sshPort, acceptRoutes,
	)
	return err
}

// DeleteExitServerByNodeID removes the row whose node_id matches.
// Used by /admin/exit-nodes delete. Idempotent — deleting a
// non-existent row is not an error in SQLite.
func DeleteExitServerByNodeID(d dbExec, nodeID string) error {
	_, err := d.Exec(qDeleteExitServerByNodeID, nodeID)
	return err
}

// SetExitServerAcceptRoutes updates just the accept_routes column
// for the given nodeID. v1.4.0 B140 — the per-row accept_routes
// toggle on /admin/exit-nodes. The pre-B140 UI only let admins
// set this value at initial node add (via the form in
// PostAdminExitNodesAdd); editing after add required either a
// re-add (which clobbered every other field) or direct SQL.
//
// state uses the same -1/0/1 tri-state as the column:
//
//	1  = true  (node accepts routes from peers)
//	0  = unset (Tailscale decides the default)
//	-1 = false (node does NOT accept routes from peers)
//
// Returns db.ErrExitServerNotFound (or a wrapped err from
// sql.ErrNoRows via the row existence check) when the node_id
// doesn't exist. The handler uses the existence check to
// distinguish "no-op because row was deleted concurrently"
// from "real error" — the former gets a 404, the latter
// gets a 500.
func SetExitServerAcceptRoutes(d dbExec, nodeID string, state int) error {
	// Validate state at the boundary. The handler also validates
	// (via parseAcceptRoutesFormValue) so this is defense-in-depth.
	if state < -1 || state > 1 {
		return fmt.Errorf("SetExitServerAcceptRoutes: state must be -1, 0, or 1 (got %d)", state)
	}
	res, err := d.Exec(qUpdateExitServerAcceptRoutes, state, nodeID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrExitServerNotFound
	}
	return nil
}

// SetExitServerIPv6Uplink stores the B538 IPv6 verdict for a relay (hostname-keyed
// because that is how the monitor and the page meet: the monitor walks
// ListExitServers and the page renders the same rows).
//
// The value is written UNCONDITIONALLY (unlike SetExitServerTailscaleIPIfEmpty): a
// relay that gains or loses an IPv6 uplink must flip the verdict in both directions,
// and the row is the only place that remembers it between ticks. Unknown (-1) is a
// legitimate write: a probe that could not be read must be able to say so instead of
// leaving a stale "yes" that keeps `::/0` advertised.
func SetExitServerIPv6Uplink(d dbExec, hostname string, verdict int) error {
	if verdict < RelayIPv6Unknown || verdict > RelayIPv6Yes {
		return fmt.Errorf("SetExitServerIPv6Uplink: verdict must be -1, 0 or 1 (got %d)", verdict)
	}
	res, err := d.Exec(`UPDATE exit_servers SET ipv6_uplink = $1 WHERE hostname = $2`, verdict, hostname)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrExitServerNotFound
	}
	return nil
}

// ExitServerIPv6Uplink reads the stored tri-state verdict for a relay (B547).
//
// It returns RelayIPv6Unknown for a missing row AND for any read error, because every
// caller uses the value to DECIDE something about a relay (withhold `::/0` or not), and
// "we know nothing" must mean "change nothing" — the same rule the monitor applies to its
// probe results. The B546 row holds the CONFIRMED verdict (two consecutive NOs), so a
// caller may treat RelayIPv6No as a measurement rather than a single sample.
func ExitServerIPv6Uplink(d *sql.DB, hostname string) int {
	if d == nil {
		return RelayIPv6Unknown
	}
	var v int
	if err := d.QueryRow(`SELECT ipv6_uplink FROM exit_servers WHERE hostname = $1`, hostname).Scan(&v); err != nil {
		return RelayIPv6Unknown
	}
	return v
}

// GetExitServerHostname returns the hostname for a given node_id
// (empty string + nil error when the row doesn't exist). Used by
// the B140 handler for the audit log message: we want to log the
// human-readable hostname, not the numeric node_id. The pre-B140
// code only updated the column without checking; the B140 audit
// message is "exit_node_set_accept_routes node=<hostname>
// state=<state>" so the audit reader can see the change at a
// glance without joining against headscale.
func GetExitServerHostname(d dbExec, nodeID string) (string, error) {
	var hostname string
	err := d.QueryRow(qSelectExitServerByNodeID, nodeID).Scan(&hostname)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hostname, err
}

// InsertIgnoreExitServerOnDiscovery inserts a new row if and only
// if no row for nodeID exists yet. Used by ensureExitServers() at
// the top of AdminExitNodes: every headscale node that either has
// the tag:exit-node tag OR advertises any route becomes a candidate,
// and we want the row to appear — but if an admin has already
// manually added (and possibly disabled!) the same node, INSERT OR
// IGNORE respects the existing row (preserves admin intent and
// admin-set enabled flag).
//
// The helper takes tailscale_ip as a single string. The caller
// (ensureExitServers) joins headscale's []IPAddresses with comma
// to keep the storage format consistent with the v0.20 schema
// (TEXT, comma-joined). The discovery path doesn't set ssh_target,
// ssh_key_path, description, or accept_routes — those are
// admin-curated and stay default (” / 0).
func InsertIgnoreExitServerOnDiscovery(d dbExec, nodeID, hostname, tailscaleIP string) error {
	_, err := d.Exec(qInsertExitServerOnDiscovery, nodeID, hostname, tailscaleIP)
	return err
}
