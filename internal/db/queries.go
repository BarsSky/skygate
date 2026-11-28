// Package db — SQL query constants.
//
// 2026-07-11: refactor v0.6.0 (Этап 9). Before this file existed, the same
// SQL strings were duplicated across 12+ handlers and telegram command files
// (we counted 57 raw SQL strings in handlers alone). Two practical problems:
//
//  1. Refactor hazard — adding a column to a table meant hunting the
//     string in every handler. The "INSERT INTO exit_rule_logs" pattern
//     appeared 10 times verbatim; subtle drift ("INSERT INTO exit_rule_logs "
//     vs "INSERT INTO  exit_rule_logs ") was possible.
//
//  2. Discoverability — knowing whether `device_rules` had a `parent_domain`
//     column required grep across the handlers package. A change like
//     "rename target_type enum value" had no central location to update.
//
// queries.go groups the canonical SQL strings by table, with package-level
// `const` blocks so callers reference `qInsertExitRuleLog` instead of a
// free-floating string literal. Comment blocks per table document the
// schema (column list) so a reader doesn't have to flip to migrations.go.
//
// IMPORTANT: this file is read-only metadata. The actual query parameters
// (?, ?, ...) are kept inline; the Go SQL driver handles the parameter
// expansion. Do NOT use fmt.Sprintf to build queries from constants — that
// re-introduces SQL injection for the parameters that do vary.
//
// Helper functions that wrap these constants (AppendExitRuleLog,
// MarkACLApplied, etc.) live in the table-named files next to this one.
package db

// ---------------------------------------------------------------
// exit_rule_logs  —  v0.20 migration
//   id           INTEGER PRIMARY KEY AUTOINCREMENT
//   version      INTEGER NOT NULL
//   action       TEXT    NOT NULL  ('apply'|'delete'|'sync'|'rollback'|
//                                   'apply_fail'|'delete_fail'|'rollback_fail'|
//                                   'autoupdate'|'api_bulk')
//   detail       TEXT    DEFAULT ''
//   created_at   INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	qInsertExitRuleLog = `INSERT INTO exit_rule_logs (version, action, detail) VALUES ($1, $2, $3)`
)

// qSelectLastSyncForExitNode returns the most recent sync log line that
// mentions `?` (an exit_node name) in its detail. Used by the admin node
// load dashboard to show "last sync" per exit-node. The detail column is
// free-form text so we LIKE-match.
const qSelectLastSyncForExitNode = `SELECT COALESCE(MAX(created_at), 0) FROM exit_rule_logs WHERE action = 'sync' AND detail LIKE $1`

// qSelectRecentExitRuleLogs powers the admin /admin/exit-rules page top
// panel (latest 20 log lines, newest first).
const qSelectRecentExitRuleLogs = `SELECT version, action, detail, created_at FROM exit_rule_logs ORDER BY id DESC LIMIT 20`

// ---------------------------------------------------------------
// acl_snapshots  —  v0.20 migration
//   id                INTEGER PRIMARY KEY AUTOINCREMENT
//   version           INTEGER NOT NULL
//   config            TEXT    NOT NULL  (BLOB of the headscale HuJSON policy)
//   created_by        TEXT    NOT NULL
//   applied_success   INTEGER DEFAULT NULL  (NULL = pending, 0 = failed, 1 = ok)
//   error_msg         TEXT    DEFAULT ''
//   created_at        INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	// qMaxACLVersion returns the largest version ever assigned; +1 is the
	// next version number for a new snapshot.
	qMaxACLVersion = `SELECT COALESCE(MAX(version), 0) FROM acl_snapshots`

	// qInsertACLSnapshot stores a brand-new snapshot. The version is
	// supplied by the caller (typically NextACLVersion(db)+1) so multiple
	// writers in the same process don't collide on the auto-increment id.
	qInsertACLSnapshot = `INSERT INTO acl_snapshots (version, config, created_by, applied_success) VALUES ($1, $2, $3, 1)`

	// qMarkACLApplied is fired after headscale has accepted the policy.
	qMarkACLApplied = `UPDATE acl_snapshots SET applied_success = 1 WHERE version = $1`

	// qMarkACLFail records a failure reason. error_msg must be non-NULL
	// (the column allows TEXT but headscale error strings can be long).
	qMarkACLFail = `UPDATE acl_snapshots SET applied_success = 0, error_msg = $1 WHERE version = $2`

	// qSelectACLConfig reads the HuJSON policy BLOB for a given version.
	// Rollback handlers feed this back into headscale.
	qSelectACLConfig = `SELECT config FROM acl_snapshots WHERE version = $1`

	// qLastAppliedACLVersion powers the telegram /status command.
	qLastAppliedACLVersion = `SELECT COALESCE(MAX(version), 0) FROM acl_snapshots WHERE applied_success = 1`

	// qSelectRecentACLSnapshots powers the admin /admin/exit-rules page
	// (latest 10 snapshots, newest first).
	qSelectRecentACLSnapshots = `SELECT version, created_by, applied_success, error_msg, created_at FROM acl_snapshots ORDER BY version DESC LIMIT 10`
)

// ---------------------------------------------------------------
// audit_log  —  v0.25 migration
//   id           INTEGER PRIMARY KEY AUTOINCREMENT
//   user_id      INTEGER DEFAULT 0
//   username     TEXT    DEFAULT ''
//   action       TEXT    NOT NULL
//   detail       TEXT    DEFAULT ''
//   ip_address   TEXT    DEFAULT ''   (currently unused — left in schema
//                                       so a future change doesn't need a
//                                       migration)
//   created_at   INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	// qInsertAuditLog — used by handlers.audit and the telegram /ack
	// /restart helpers.
	qInsertAuditLog = `INSERT INTO audit_log (user_id, username, action, detail) VALUES ($1, $2, $3, $4)`

	// qSelectAuditActions returns the distinct action values present in
	// audit_log. Used by the admin /admin/audit filter dropdown.
	qSelectAuditActions = `SELECT DISTINCT action FROM audit_log ORDER BY action`
)

// ---------------------------------------------------------------
// portal_users  —  v0.25 migration (bootstrap)
//   id                  INTEGER PRIMARY KEY AUTOINCREMENT
//   username            TEXT UNIQUE NOT NULL
//   password_hash       TEXT NOT NULL
//   is_admin            INTEGER NOT NULL DEFAULT 0
//   headscale_user_id   INTEGER          (FK to headscale user_id, set after HS create)
//   created_at          INTEGER NOT NULL DEFAULT (strftime('%s','now'))
//   theme               TEXT NOT NULL DEFAULT 'linear'
// ---------------------------------------------------------------

const (
	qSelectUserByName      = `SELECT id, password_hash, is_admin FROM portal_users WHERE username = $1`
	qSelectUserIDByName    = `SELECT id FROM portal_users WHERE username = $1`
	qSelectAllPortalUsers  = `SELECT id, username, is_admin, headscale_user_id, created_at, theme, subnet_cidr, subnet_status, subnet_router_node_id, is_primary FROM portal_users ORDER BY id`
	qSelectPortalUsernames = `SELECT username FROM portal_users ORDER BY id`
	// 2026-07-16: v0.13.0 — per-plane ACL. qSelectPortalUsernamesForPlane
	// returns usernames of every portal user on a given control plane
	// ("" = the global default, matched against rows with no override).
	// Used by acl.GenerateACLForPlane to build a policy that only
	// includes identities on that plane — headscale rejects
	// unknown identities, so we can't mix plane A and plane B
	// identities in one policy.
	//
	// 2026-08-10: v0.33.1.41 — Issue 4 infra user. Filter
	// out rows with NULL headscale_user_id: the V054 migration
	// creates the 'infra' portal_users row at startup BEFORE
	// the headscale user is provisioned (ensureInfraUser
	// runs after V054 and may fail if headscale is briefly
	// unreachable). Including such a row in the ACL would
	// add `infra@<baseDomain>` as an identity that headscale
	// doesn't have, and the policy apply would fail with
	// "user not found". The filter makes the ACL builder
	// skip the row until ensureInfraUser links it on a later
	// tick — first apply after the link goes through picks
	// it up automatically. Same logic applies to any future
	// system users (e.g. a "service-bot" account).
	qSelectPortalUsernamesForPlane = `SELECT username FROM portal_users WHERE headscale_user_id IS NOT NULL AND (headscale_url = $1 OR (headscale_url = '' AND $2 = '')) ORDER BY id`
	// 2026-07-17: v0.17.0 — per-user subnet CIDR. Joins
	// portal_users (for username + plane) with user_subnets
	// (for the per-user 10.0.<uid>.0/24 CIDR). LEFT JOIN
	// because most users don't have a subnet allocated
	// yet — we just want the cidr (NULL/empty if absent).
	// The ACL builder uses this to extend the per-user
	// `dst: [user:*]` rule to `dst: [user:*, 10.0.<uid>.0/24:*]`
	// for users with a subnet.
	qSelectUserSubnetsForPlane = `
		SELECT p.username, COALESCE(s.cidr, '')
		  FROM portal_users p
		  LEFT JOIN user_subnets s ON s.user_id = p.id
		 WHERE p.headscale_url = $1 OR (p.headscale_url = '' AND $2 = '')
		 ORDER BY p.id`
	// 2026-07-17: v0.17.1 — for each user on the plane,
	// return the list of (grantor, cidr) tuples that
	// the grantee is allowed to access. The ACL builder
	// in v0.17.0 reads this to extend each user's
	// per-user dst list with every grantor's CIDR.
	// Returns one row per (grantee, grantor) pair
	// (zero rows if the grantee has no shares — the
	// caller treats that as "no extra dst entries").
	// LEFT JOIN is NOT needed: a share row only
	// exists if the grantor has a subnet (Grant
	// pre-checks this), and we don't want to surface
	// shares whose grantor has since had their
	// subnet disabled. So inner join is the right
	// choice — the acl builder trusts that any
	// CIDR returned here is currently routable.
	qSelectSharedSubnetsForPlane = `
		SELECT p_grantee.username, p_grantor.username, s.cidr
		  FROM user_subnet_shares sh
		  JOIN user_subnets s ON s.user_id = sh.grantor_user_id
		  JOIN portal_users p_grantor ON p_grantor.id = sh.grantor_user_id
		  JOIN portal_users p_grantee ON p_grantee.id = sh.grantee_user_id
		 WHERE (p_grantor.headscale_url = $1 OR (p_grantor.headscale_url = '' AND $2 = ''))
		   AND (p_grantee.headscale_url = $3 OR (p_grantee.headscale_url = '' AND $4 = ''))
		 ORDER BY p_grantee.username, p_grantor.username`
	// v0.22.0 — mesh (shared network) membership
	// visibility. For every (member, other_member) pair
	// within an active mesh on the given plane, return
	// (member_username, other_member_username,
	// other_member_cidr). The ACL builder reads this
	// the same way it reads GetSharedSubnetsForPlane:
	// for each user U on the plane, extend U's
	// per-user dst list with the CIDR of every other
	// member of every active mesh U belongs to.
	//
	// Self-pairs (U, U, U.cidr) are filtered out
	// because the per-user rule already includes the
	// user's own CIDR (v0.17.0). The mesh membership
	// table has the (mesh_id, user_id) PK; the query
	// joins mesh_members twice (once for "self" =
	// the user, once for "other" = the other member)
	// and the meshes table for the active-status
	// filter. The s.cidr LEFT JOIN means a user
	// without an allocated subnet contributes no rows
	// to the dst extension (we can't grant access to
	// a CIDR that doesn't exist yet).
	//
	// The plane filter applies to BOTH sides of the
	// pair (both users must be on the same headscale
	// instance — multi-plane deploys only bridge
	// within a plane, matching the v0.17.1 share
	// semantics).
	qSelectMeshMembershipsForPlane = `
		SELECT p_self.username, p_other.username, COALESCE(s_other.cidr, '')
		  FROM mesh_members mm_self
		  JOIN mesh_members mm_other
		    ON mm_other.mesh_id = mm_self.mesh_id
		   AND mm_other.user_id != mm_self.user_id
		  JOIN meshes m ON m.id = mm_self.mesh_id
		  JOIN portal_users p_self  ON p_self.id  = mm_self.user_id
		  JOIN portal_users p_other ON p_other.id = mm_other.user_id
		  LEFT JOIN user_subnets s_other ON s_other.user_id = mm_other.user_id
		 WHERE m.status = 'active'
		   AND (p_self.headscale_url  = $1 OR (p_self.headscale_url  = '' AND $2 = ''))
		   AND (p_other.headscale_url = $3 OR (p_other.headscale_url = '' AND $4 = ''))
		 ORDER BY p_self.username, p_other.username`
	// v0.13.0 — list every distinct (url, api_key) plane with a user
	// count. Used by the per-plane ACL pipeline to iterate all
	// planes and push the right policy to each. Empty
	// headscale_url = the global default.
	qSelectControlPlanes = `SELECT headscale_url, COUNT(*) FROM portal_users GROUP BY headscale_url`
	qSelectUserByID      = `SELECT username, headscale_user_id FROM portal_users WHERE id = $1`
	qSelectUserNameByID  = `SELECT username FROM portal_users WHERE id = $1`
	qSelectUserHSByID    = `SELECT headscale_user_id, username FROM portal_users WHERE id = $1`
	qSelectPasswordHash  = `SELECT password_hash FROM portal_users WHERE id = $1`
	qSelectHSIDByID      = `SELECT headscale_user_id FROM portal_users WHERE id = $1`
	qInsertPortalUser    = `INSERT INTO portal_users (username, password_hash, is_admin, headscale_user_id) VALUES ($1, $2, $3, $4) RETURNING id`
	// qInsertPortalUserAdopt powers db.InsertPortalUserAdopt.
	// v1.4.0 B141: "Adopt as skygate user" button on /admin/users
	// HSOrphans list. The pre-B141 admin UI only DISPLAYED the
	// orphans list (users.go:79) — to adopt one the operator had
	// to run a manual SQL INSERT into portal_users with the
	// headscale_user_id, plus a separate API call to set the
	// password. B141 wraps that into a single button.
	//
	// Uses ON CONFLICT(username) DO NOTHING so two concurrent
	// adopt clicks on the same orphan produce exactly one row
	// (the second click gets 0 rows affected, the handler
	// returns a friendly "already adopted" flash instead of
	// an error). The (theme, font_family, font_scale,
	// selection_bg) columns are intentionally omitted from
	// the INSERT — the V057 migration's column defaults
	// ('linear' / 'manrope' / 0 / '') apply on insert.
	qInsertPortalUserAdopt = `INSERT INTO portal_users (username, password_hash, is_admin, headscale_user_id) VALUES ($1, $2, 0, $3) ON CONFLICT(username) DO NOTHING RETURNING id`
	// 2026-09-12: v1.5.2 admin-user-sync T5 — promote_to_admin flag
	// on the orphan-adopt path. is_admin is parameterized (NOT
	// hardcoded to 0 like qInsertPortalUserAdopt) so the operator
	// can adopt an orphan that should be the skygate admin user.
	// The companion handler (PostAdminHSOrphanAdopt) reads the
	// promote_to_admin form field and dispatches to either
	// InsertPortalUserAdopt or InsertPortalUserAdoptAdmin.
	qInsertPortalUserAdoptAdmin = `INSERT INTO portal_users (username, password_hash, is_admin, headscale_user_id) VALUES ($1, $2, $3, $4) ON CONFLICT(username) DO NOTHING RETURNING id`
	qUpdatePasswordHash         = `UPDATE portal_users SET password_hash = $1 WHERE id = $2`
	qUpdatePortalUsername       = `UPDATE portal_users SET username = $1 WHERE id = $2`
	qUpdatePortalUserIsAdmin    = `UPDATE portal_users SET is_admin = $1 WHERE id = $2`
	qDeletePortalUserByID       = `DELETE FROM portal_users WHERE id = $1`
)

// 2026-09-19: v0.72 (B264) — the immutable primary admin.
//
// is_primary marks the bootstrap/root admin (SKYGATE_ADMIN_USER). At most
// one row carries it (partial UNIQUE index portal_users_one_primary_uniq,
// V072); that row can never be demoted, deleted or renamed from
// /admin/users.
//
// Kept in their own const block (rather than appended to the portal_users
// block above) so adding them does not re-align that pre-existing block.
//
// qSelectPortalIsAdminByID / qSelectPortalIsPrimaryByID return one column
// scanned into an int + compared to 1, replacing the pre-B264 inline
// `SELECT is_admin FROM portal_users WHERE id = $1` in
// PostAdminUserPromote. `$N` is the universal placeholder form (pgx and
// modernc.org/sqlite both bind it), and the "no row" case is mapped to
// ErrUserNotFound by the helpers in portal_users.go.
const (
	qSelectPortalIsAdminByID   = `SELECT is_admin FROM portal_users WHERE id = $1`
	qSelectPortalIsPrimaryByID = `SELECT is_primary FROM portal_users WHERE id = $1`
	qCountPortalAdmins         = `SELECT COUNT(*) FROM portal_users WHERE is_admin = 1`
	qUpdatePortalUserIsPrimary = `UPDATE portal_users SET is_primary = $1 WHERE id = $2`
)

// qSelectOtherHSUserIDs returns the headscale_user_id values of every
// portal user EXCEPT the one whose id matches `$1`. Used by
// nodeownership.Backfill's Strategy A to short-circuit a node already
// claimed by a different portal user.
//
// 2026-09-15 (B256) — was `headscale_user_id != ”`. port_users.headscale_user_id
// is INTEGER (migrations_pg.go:145 + :184, NOT NULL DEFAULT 0 after
// the v0.28 denormalisation). PostgreSQL refuses to cast `”` to
// integer and raises SQLSTATE 22P02 "invalid input syntax for type
// integer: """ the moment the `id != $1` filter returns ≥1 row —
// which is every per-user Backfill call from the AutoBackfill 5-min
// ticker. SQLite is permissive about cross-type comparison so the
// bug was invisible to OpenTestPG-less unit tests (which is why it
// shipped). Filter `!= 0` instead — covers both the pre-v0.28 NULL
// sentinel (NULL != 0 → NULL → AND treats as FALSE) and the
// post-v0.28 zero sentinel.
const qSelectOtherHSUserIDs = `SELECT headscale_user_id FROM portal_users WHERE id != $1 AND headscale_user_id IS NOT NULL AND headscale_user_id != 0`

// ---------------------------------------------------------------
// devices  —  v0.25 migration
//   id                INTEGER PRIMARY KEY AUTOINCREMENT
//   user_id           INTEGER NOT NULL
//   hostname          TEXT NOT NULL
//   node_id           TEXT DEFAULT ''
//   headscale_node_id TEXT DEFAULT ''
//   ip_addresses      TEXT DEFAULT ''
//   os                TEXT DEFAULT ''
//   last_seen         INTEGER DEFAULT 0
//   online            INTEGER DEFAULT 0
//   created_at        INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	// QSelectUserDevices is the user-scoped device list over the `devices`
	// table. Since B505 (2026-11-20) that table is a maintained PROJECTION of
	// the live tailnet (liveness from headscale, owner + platform marker from
	// node_owner_map), refreshed on every node-discovery tick — before that it
	// was created by the schema and written by nothing, so it answered zero rows
	// on a tailnet with fifteen live nodes. It is still not authoritative: when a
	// caller needs the CURRENT state, read headscale, exactly as the pages do.
	// Kept exported because a handler may want the *sql.Rows for enrichment.
	QSelectUserDevices = `SELECT id, hostname, last_seen FROM devices WHERE user_id = $1 ORDER BY hostname`
)

// ---------------------------------------------------------------
// device_rules  —  v0.20 + v0.21 + v0.22 + v0.25
//   id              INTEGER PRIMARY KEY AUTOINCREMENT
//   user_id         INTEGER NOT NULL
//   device_id       INTEGER NOT NULL
//   exit_node_id    TEXT NOT NULL
//   target_type     TEXT NOT NULL DEFAULT 'domain'  ('ip'|'subnet'|'domain')
//   target_value    TEXT NOT NULL
//   action          TEXT NOT NULL DEFAULT 'accept'  ('accept'|'deny')  v0.21
//   device_ip       TEXT NOT NULL DEFAULT ''                          v0.22
//   parent_domain   TEXT NOT NULL DEFAULT ''                          v0.25
//   enabled         INTEGER DEFAULT 1
//   created_at      INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	qCountAllEnabledRules     = `SELECT COUNT(*) FROM device_rules WHERE enabled = 1`
	qCountDeviceEnabledRules  = `SELECT COUNT(*) FROM device_rules WHERE device_id = $1 AND enabled = 1`
	qDistinctEnabledExitNodes = `SELECT DISTINCT exit_node_id FROM device_rules WHERE enabled = 1 AND exit_node_id != ''`
	qCountRulesByExitNode     = `SELECT exit_node_id, COUNT(*) FROM device_rules WHERE enabled = 1 AND exit_node_id != '' GROUP BY exit_node_id`
	qCountRulesForExitNode    = `SELECT COUNT(*) FROM device_rules WHERE enabled = 1 AND exit_node_id = $1`
)

// qSelectEnabledACLEntries is used by GenerateACL to walk every rule and
// build the per-device HuJSON entries. v0.28.0: also returns
// user_name + device_hostname so the ACL builder can render
// src as tag:dev-<user>-<device> (preferred) instead of
// src = device_ip (fallback for pre-v0.28.0 rows where the
// backfill left the new columns empty).
//
// v1.5.2 (B188.2): also returns exit_node_id so the ACL
// builder can attach a per-CIDR `via=[exit_node_tag]` constraint
// when the device has a per-device exit_node_pref that matches
// the rule's exit_node. The pre-B188.2 ACL pinned autogroup:internet
// for the device (per-device catch-all via=[exit_node_tag]) which
// was wrong: the user-facing /my/exit-rules feature is a per-CIDR
// pinning mechanism, not a "all internet via X" toggle. The new
// per-CIDR via= gives the user selective routing — youtube.com
// via emilia, banking.com direct, etc.
const qSelectEnabledACLEntries = `SELECT target_type, target_value, action, COALESCE(device_ip, '') AS device_ip, COALESCE(user_name, '') AS user_name, COALESCE(device_hostname, '') AS device_hostname, COALESCE(exit_node_id, '') AS exit_node_id, COALESCE(device_id, 0) AS device_id FROM device_rules WHERE enabled = 1`

// qSelectEnabledDomainRules is used by the autoupdater (resolves DNS → /32
// and inserts derived rules).
const qSelectEnabledDomainRules = `SELECT id, user_id, device_id, exit_node_id, target_value, action, COALESCE(device_ip, '') FROM device_rules WHERE enabled = 1 AND target_type = 'domain'`

// qSelectEnabledSubnetIPRules powers the per-exit-node "available routes"
// list (the autoupdater fetches what's already enforced).
const qSelectEnabledSubnetIPRules = `SELECT DISTINCT exit_node_id, target_value FROM device_rules WHERE enabled = 1 AND (target_type = 'ip' OR target_type = 'subnet') ORDER BY exit_node_id`

// qSelectSubnetRoutesForExitNode is used by the route-setup script
// generator to enumerate per-exit-node subnets and IPs.
const qSelectSubnetRoutesForExitNode = `SELECT target_value FROM device_rules WHERE enabled = 1 AND exit_node_id = $1 AND target_type IN ('subnet', 'ip')`

// qDeleteRuleByID removes a single rule. Cascading to derived /32 entries
// is the caller's job (see exit_rules_form_my.go PostDeleteExitRule).
const qDeleteRuleByID = `DELETE FROM device_rules WHERE id = $1`

// qDeleteRulesByIDOrParentDomain is the cascade used by the delete flow
// when deleting a domain rule: also drop any /32 entries that have
// parent_domain = ?.
const qDeleteRulesByIDOrParentDomain = `DELETE FROM device_rules WHERE user_id = $1 AND (id = $2 OR (target_type = 'subnet' AND parent_domain = $3))`

// qDeleteRulesByIDAndUser is the safe-by-ownership single delete.
const qDeleteRulesByIDAndUser = `DELETE FROM device_rules WHERE id = $1 AND user_id = $2`

// qSelectRuleAdminContext reads ONE device_rules row together with the identity of the
// user who owns it, WITHOUT a user filter. It exists for the ADMIN delete path
// (B379 / TD-29): an admin acts on behalf of the rule's owner, so the handler must
// first learn who that is, and only then may it run the same cascade the owner's own
// delete runs — otherwise an admin delete would silently skip the derived /32 children
// (whose cascade is scoped by user_id) and the auto-updater would put them straight
// back on its next tick.
const qSelectRuleAdminContext = `SELECT user_id, COALESCE(user_name, ''), device_id,
       COALESCE(exit_node_id, ''), target_type, target_value,
       COALESCE(parent_domain, ''), COALESCE(all_devices, 0)
  FROM device_rules WHERE id = $1`

// qDeleteRulesByDeviceID removes every device_rules row that
// references the given headscale node ID. Used by the
// comprehensive device-delete flow (B171, v1.5.2) to clean up
// orphaned rules after the node is gone from headscale —
// without this, the next ACL regen would emit a HuJSON policy
// that still names a non-existent device, which headscale
// rejects (400 Bad Request on the SetPolicy call).
//
// The DELETE is safe-by-id: device_id is unique per
// (user_id, device_id) combination, so we don't need a
// user_id guard here. The caller (PostMyDeviceDelete /
// PostAdminDeviceDelete) has already verified that the
// device belongs to the user (or that the request is
// admin-scoped), so a "wrong user deleting the wrong
// device_rules" race is impossible.
const qDeleteRulesByDeviceID = `DELETE FROM device_rules WHERE device_id = $1`

// qCountEnabledUserRulesNonSubnet is used by the per-user quota panel
// (counts the "logical" rules, treating parent_domain IS NOT NULL /32
// rules as already-counted under their parent domain).
const qCountEnabledUserRulesNonSubnet = `SELECT COUNT(*) FROM device_rules WHERE user_id = $1 AND enabled = 1 AND (target_type != 'subnet' OR COALESCE(parent_domain, '') = '')`

// ─── B351 (2026-10-05) — the admin page's REAL counters ───────────────────────
//
// The four GROUP BY queries behind db.AdminRuleCounters. They exist because the
// page used to derive its user/device counters from the 50-row page slice (see
// rule_counts_b351.go for the measured report). The quota query mirrors
// qCountEnabledUserRulesNonSubnet EXACTLY — the badge must quote the number the
// insert guard enforces, not a second definition of "user-facing".
const qCountEnabledRulesByUser = `SELECT user_id, COUNT(*) FROM device_rules WHERE enabled = 1 GROUP BY user_id`

const qCountUserFacingRulesByUser = `SELECT user_id, COUNT(*) FROM device_rules WHERE enabled = 1 AND (target_type != 'subnet' OR COALESCE(parent_domain, '') = '') GROUP BY user_id`

const qCountEnabledRulesByUserDevice = `SELECT user_id, device_id, COUNT(*) FROM device_rules WHERE enabled = 1 GROUP BY user_id, device_id`

const qCountEnabledRulesByUserDeviceExit = `SELECT user_id, device_id, COALESCE(exit_node_id, ''), COUNT(*) FROM device_rules WHERE enabled = 1 GROUP BY user_id, device_id, COALESCE(exit_node_id, '')`

// qBackfillDeviceRuleUserNames is the missing twin of the runtime
// device_hostname backfill. The one-time V0.44 migration filled user_name once;
// the auto-updater's raw INSERTs (sync.go) have listed neither column ever since,
// so 220 of 349 live rows carried an empty owner. The EXISTS guard leaves rows
// whose portal_users entry is gone untouched (the ACL resolves those from
// node_owner_map by device_id since B265).
const qBackfillDeviceRuleUserNames = `UPDATE device_rules SET user_name = (SELECT username FROM portal_users WHERE id = device_rules.user_id) WHERE COALESCE(user_name, '') = '' AND EXISTS (SELECT 1 FROM portal_users WHERE id = device_rules.user_id)`

// qCountUserRulesWithExistingDomain is used by insertRuleUnique to check
// whether a duplicate (user, device, exit_node, domain) already exists.
const qSelectRuleByComposite = `SELECT id FROM device_rules WHERE user_id = $1 AND device_id = $2 AND exit_node_id = $3 AND target_type = $4 AND target_value = $5 LIMIT 1`

// qSelectExistingDomainForUpdate reads parent_domain from a row before
// update (used by the insert form to decide whether to insert or upsert).
const qSelectParentDomainByID = `SELECT COALESCE(parent_domain, '') FROM device_rules WHERE id = $1`

// qSelectDomainRuleForInsertDedup checks for an existing domain rule at
// (user, device, exit_node, domain) before a new insert.
const qSelectDomainRuleForInsertDedup = `SELECT id FROM device_rules WHERE user_id = $1 AND device_id = $2 AND exit_node_id = $3 AND target_type = 'domain' AND target_value = $4 LIMIT 1`

// qSelectSubnet32ForDomain finds existing /32 rows derived from a domain
// (used by both the delete cascade and the autoupdater).
const qSelectSubnet32ForDomain = `SELECT id, target_value FROM device_rules WHERE user_id = $1 AND device_id = $2 AND exit_node_id = $3 AND target_type = 'subnet' AND target_value LIKE '%/32' AND COALESCE(parent_domain, '') = $4`

// qSelectSubnet32NoParentDomain is the pre-cascade variant: /32 entries
// without a parent_domain, but for the same (user, device, exit_node) tuple.
const qSelectSubnet32NoParentDomain = `SELECT id, target_value FROM device_rules WHERE user_id = $1 AND device_id = $2 AND exit_node_id = $3 AND target_type = 'subnet' AND target_value LIKE '%/32'`

// qInsertDeviceRule is the canonical INSERT for a new rule. Action and
// parent_domain are caller-supplied (caller picks 'accept'/'deny' and
// whether to record a parent_domain link).
//
// 2026-08-17 (B125): ON CONFLICT clause closes the
// SELECT-then-INSERT race that previously let duplicate rows
// accumulate (Goal 37 found 114 redundant rules). The conflict
// target matches the UNIQUE INDEX device_rules_natural_key_uniq
// from migrateV056PG. DO UPDATE SET id = device_rules.id is a
// no-op that returns the EXISTING row's id when the conflict
// fires (PG's DO NOTHING can't RETURNING the old id) — so
// AppendDeviceRule is now a true "insert or get-existing" with
// no race window, returning the row's id in both cases.
const qInsertDeviceRule = `INSERT INTO device_rules (user_id, device_id, exit_node_id, target_type, target_value, action, device_ip, parent_domain, group_label, user_name, device_hostname) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT (user_id, device_id, exit_node_id, target_type, target_value, parent_domain) DO UPDATE SET id = device_rules.id RETURNING id`

// qSelectUserRulesForView is used by /my/exit-rules: every enabled rule
// for a user, ordered for stable display.
// qSelectUserRulesForView is used by /my/exit-rules: every enabled rule
// owned by the requesting user, plus the B276.1 "all_devices" marker
// so the view can split per-device rules from fan-out copies without a
// second query. The marker is consulted by form_my.go's
// `allDeviceRuleKeys` fallback only if this column is missing, but
// shipping it here makes the rendering single-pass and keeps the
// `DeviceRule.AllDevices` field consistent for any caller that does
// not go through form_my.go.
//
// 2026-09-21 (B277.4): the v1.5.37 form_my.go shipped a post-process
// workaround that filled `DeviceRule.AllDevices` from a separate
// `db.ListAllDeviceRuleGroups` query after loading rows. The two-pass
// pattern was a v1.5.37-era hack while the schema side caught up.
// The column has existed since v0.74 (the v0.74 migration added
// `all_devices INTEGER NOT NULL DEFAULT 0`); the SELECT was simply
// missing it. This is the schema-correct path.
const qSelectUserRulesForView = `SELECT d.id, d.user_id, d.device_id, d.exit_node_id, d.target_type, d.target_value, COALESCE(d.action, 'accept') AS action, COALESCE(d.device_ip, '') AS device_ip, d.enabled, COALESCE(d.parent_domain, '') AS parent_domain, COALESCE(d.all_devices, 0) AS all_devices, COALESCE(d.group_label, '') AS group_label FROM device_rules d WHERE d.user_id = $1 ORDER BY d.id`

// qSelectUserRulesForViewPaged is the v1.5.43 paginated version
// of qSelectUserRulesForView. The /my/exit-rules page renders
// the full per-host + CDN-grouped structure, which is O(N²) on
// the per-(host, exitNode) row count — a user with 1500 rules
// (typical for active admin-accounts that manage many domains
// across many devices) saw 3-5s render times and >500KB HTML
// before this fix.
//
// Pagination contract:
//
//	$1 = user_id
//	$2 = LIMIT (page_size)
//	$3 = OFFSET (page * page_size)
//
// Same column shape as qSelectUserRulesForView so the existing
// scanDeviceRules path consumes the rows without changes.
const qSelectUserRulesForViewPaged = `SELECT d.id, d.user_id, d.device_id, d.exit_node_id, d.target_type, d.target_value, COALESCE(d.action, 'accept') AS action, COALESCE(d.device_ip, '') AS device_ip, d.enabled, COALESCE(d.parent_domain, '') AS parent_domain, COALESCE(d.all_devices, 0) AS all_devices, COALESCE(d.group_label, '') AS group_label FROM device_rules d WHERE d.user_id = $1 ORDER BY d.id LIMIT $2 OFFSET $3`

// qSelectUserRulesForViewCount is the COUNT(*) companion to
// qSelectUserRulesForViewPaged. Same WHERE clause (user_id +
// enabled filter). The page template renders "Showing X–Y of Z"
// using Total = COUNT(*) and the slice bounds from the paged query.
const qSelectUserRulesForViewCount = `SELECT COUNT(*) FROM device_rules d WHERE d.user_id = $1`

// qSelectAllRulesForAdmin is the cross-user admin view; LEFT JOIN onto
// portal_users so the row carries username even if the user was deleted.
// qSelectAllRulesForAdmin is the cross-user admin view. The
// `all_devices` column is part of the SELECT (B277.4) so the admin
// template can render the "все мои устройства" badge on
// /admin/exit-rules — before B277.4 the admin view had no way to
// tell a per-device rule apart from a fan-out copy. The
// LEFT JOIN onto portal_users is preserved.
const qSelectAllRulesForAdmin = `SELECT r.id, r.user_id, r.device_id, r.exit_node_id, r.target_type, r.target_value, r.action, COALESCE(r.parent_domain, ''), r.created_at, r.enabled, COALESCE(r.device_ip, '') AS device_ip, COALESCE(u.username, '?') AS user_name, COALESCE(r.all_devices, 0) AS all_devices, COALESCE(r.group_label, '') AS group_label FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id ORDER BY r.id`

// qSelectAllRulesForAdminPaged (v1.5.43; the WINDOW was renegotiated by B358) —
// the rules of the admin page, scoped to the groups that page windows. Same
// 13-column shape as qSelectAllRulesForAdmin / qSelectAllRulesForAdminByDevice, so
// `scanAdminRules` and the template are unchanged.
//
// B358 (2026-10-06): the window unit is the GROUP — a distinct
// `(user_id, device_id)` pair — not the rule row. Measured live: 2 users, 3 devices,
// 393 enabled rows rendered EIGHT pages of 50 rows (`ORDER BY r.user_id,
// r.device_id, r.id LIMIT $1 OFFSET $2`), with the users and the devices smeared
// across those pages, because the CDN auto-updater inserts rows per device on every
// tick and a row window cuts through a group. The LIMIT/OFFSET therefore lives on
// `qSelectAdminRuleGroups`, and this SELECT receives that page's group predicate as
// `%s` (built by adminRulesForGroupsPredicate) so it returns EVERY row of exactly
// those groups — a group is never split across pages. `fmt.Sprintf` is the only
// formatter: the predicate carries the `$N` placeholders, so the argument order is
// the predicate's order.
//
// `r.enabled = 1` matches the group window and every counter the page prints (B351's
// AdminRuleCounters): a disabled row is not part of a group, so it is neither counted
// nor rendered — before B358 the row window had no filter at all and the page showed
// disabled rules the counters did not count.
//
// The `?device=` drill-down does NOT come through here: it stays unpaged on
// qSelectAllRulesForAdminByDevice (one device is already one whole group).
//
// Ordering still keeps a group contiguous (r.user_id, r.device_id) and the rows
// inside it stable (r.id) — the property B351 C3 pinned, now expressed one level up.
const qSelectAllRulesForAdminPaged = `SELECT r.id, r.user_id, r.device_id, r.exit_node_id, r.target_type, r.target_value, r.action, COALESCE(r.parent_domain, ''), r.created_at, r.enabled, COALESCE(r.device_ip, '') AS device_ip, COALESCE(u.username, '?') AS user_name, COALESCE(r.all_devices, 0) AS all_devices, COALESCE(r.group_label, '') AS group_label FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id WHERE (%s) AND r.enabled = 1 ORDER BY r.user_id, r.device_id, r.id`

// qSelectAdminRuleGroups is B358's WINDOW: one row per distinct
// `(user_id, device_id)` group that holds at least one ENABLED rule, with the group's
// display name and its full row count. This is the query the admin page paginates.
//
//	$1 = LIMIT (groups per page)
//	$2 = OFFSET ((page-1) * groups per page)
//
// The LEFT JOIN mirrors the sibling rule queries: an orphaned row (the portal user is
// gone) still forms a group and is named "?" rather than disappearing. MAX() is only
// there because the column is not in the GROUP BY — every row of one user_id has the
// same username.
const qSelectAdminRuleGroups = `SELECT r.user_id, MAX(COALESCE(u.username, '?')) AS user_name, r.device_id, COUNT(*) AS rule_count FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id WHERE r.enabled = 1 GROUP BY r.user_id, r.device_id ORDER BY r.user_id, r.device_id LIMIT $1 OFFSET $2`

// qCountAdminRuleGroups is the unpaginated companion of qSelectAdminRuleGroups: how
// many GROUPS exist and how many distinct USERS own them. Both numbers feed the page
// counter and the «всего N устройств / M пользователей» line, so they must come from
// the database, never from the page slice (that is the B351 defect one level up).
//
// A derived table (not a GROUPING SETS/ROLLUP) is used because it is the form both
// dialects accept verbatim, and `enabled = 1` matches the window exactly.
const qCountAdminRuleGroups = `SELECT COUNT(*), COUNT(DISTINCT user_id) FROM (SELECT user_id, device_id FROM device_rules WHERE enabled = 1 GROUP BY user_id, device_id) g`

// qSelectAllRulesForAdminCount — COUNT(*) companion for the
// admin page (no JOIN needed; just rules).
//
// B358 (2026-10-06): this counted EVERY row, including disabled ones, so it
// disagreed with every counter the page shows (B351's AdminRuleCounters all scan
// `enabled = 1`) the moment any rule was disabled. It is the heading total —
// «Все правила (N)» — so it must count what the page renders.
const qSelectAllRulesForAdminCount = `SELECT COUNT(*) FROM device_rules WHERE enabled = 1`

// B520: the admin window's SWITCHED-OFF view — the same four statements without the
// enabled filter.
//
// They are separate constants rather than a parameterised predicate on purpose: the
// enabled-only text is pinned by the B358/B351 contracts (that was the fix that made
// the counters agree with the list), and rewriting those assertions for a view they
// do not describe would weaken the guard that keeps them honest. The page needs both
// views for ONE reason: the admin can switch a rule off, and a rule that vanishes
// from the list cannot be switched back on from it.
const qSelectAdminRuleGroupsAll = `SELECT r.user_id, MAX(COALESCE(u.username, '?')) AS user_name, r.device_id, COUNT(*) AS rule_count FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id GROUP BY r.user_id, r.device_id ORDER BY r.user_id, r.device_id LIMIT $1 OFFSET $2`

const qCountAdminRuleGroupsAll = `SELECT COUNT(*), COUNT(DISTINCT user_id) FROM (SELECT user_id, device_id FROM device_rules GROUP BY user_id, device_id) g`

const qSelectAllRulesForAdminCountAll = `SELECT COUNT(*) FROM device_rules`

const qSelectAllRulesForAdminPagedAll = `SELECT r.id, r.user_id, r.device_id, r.exit_node_id, r.target_type, r.target_value, r.action, COALESCE(r.parent_domain, ''), r.created_at, r.enabled, COALESCE(r.device_ip, '') AS device_ip, COALESCE(u.username, '?') AS user_name, COALESCE(r.all_devices, 0) AS all_devices, COALESCE(r.group_label, '') AS group_label FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id WHERE (%s) ORDER BY r.user_id, r.device_id, r.id`

// qSelectAllRulesForAdminByDevice is the cross-user admin view
// filtered to a single device hostname. The LEFT JOIN onto
// node_owner_map is what lets us filter by hostname (which is
// the user-facing identifier) instead of the headscale node_id
// (the DB key). Used by the per-device "dead rules" drill-down
// from /admin/devices.
//
// B349 (2026-10-04) — THIS QUERY WAS MISSING `all_devices`, SO EVERY CALL FAILED.
//
// B277.4 added `COALESCE(r.all_devices, 0) AS all_devices` to this view's
// sibling (`qSelectAllRulesForAdmin`) and to the shared scan loop
// (`getAllRulesForAdminQuery`, which reads 13 destinations: …, &r.UserName, &ad)
// — but not to THIS constant, which kept 12 columns. Both queries go through that
// one scan, so the filtered drill-down answered every request with
//
//	sql: expected 12 destination arguments in Scan, not 13
//
// and the page rendered that as a raw 500. Measured live: clicking any device on
// /admin/exit-rules (or arriving from the new B348 index) produced an error page,
// which the operator reported as «пропали правила из админ страницы exit rules и по
// остальным устройствам что не skyworker» — the rules were fine, the FILTERED VIEW
// of them was a 500. The column list below now matches its sibling exactly; the
// two are asserted to agree by scripts/check_b349_admin_device_filter_500.sh and by
// TestGetAllRulesForAdminQueries_B349, which runs BOTH queries (the behavioural
// half: a text-only contract cannot prove the scan and the SELECT agree).
//
// 2026-08-06: introduced for the /admin/exit-rules?device=NAME
// drill-down. The previous behavior was that the link from the
// per-device dead-rule count badge on /admin/devices pointed
// at /admin/exit-rules?device=NAME but the handler didn't filter
// — the operator saw all rules across all devices and had to
// scroll. Now the handler respects the query string.
//
// The hostname match is case-insensitive (LOWER on both sides)
// because /admin/devices stores hostnames in lowercase (see
// backfillNodeOwnership in internal/nodeownership), but a hand-
// edited `?device=` URL parameter could be any case.
const qSelectAllRulesForAdminByDevice = `SELECT r.id, r.user_id, r.device_id, r.exit_node_id, r.target_type, r.target_value, r.action, COALESCE(r.parent_domain, ''), r.created_at, r.enabled, COALESCE(r.device_ip, '') AS device_ip, COALESCE(u.username, '?') AS user_name, COALESCE(r.all_devices, 0) AS all_devices, COALESCE(r.group_label, '') AS group_label FROM device_rules r LEFT JOIN portal_users u ON u.id = r.user_id LEFT JOIN node_owner_map n ON CAST(n.node_id AS INTEGER) = r.device_id WHERE LOWER(COALESCE(n.hostname, '')) = LOWER($1) ORDER BY r.id`

// qSelectTargetTypeByIDForDelete reads (target_type, parent_domain) of a
// single rule; the delete handler uses it to decide between single-row
// delete and cascade.
const qSelectTargetTypeByIDForDelete = `SELECT target_type, COALESCE(parent_domain, '') FROM device_rules WHERE id = $1 AND user_id = $2`

// qCountRulesByUserDeviceEnabled is the "this user has too many rules on
// this device" guard used by insertRuleUnique.
const qCountRulesByUserDeviceEnabled = `SELECT COUNT(*) FROM device_rules WHERE user_id = $1 AND device_id = $2 AND enabled = 1 AND (target_type != 'subnet' OR COALESCE(parent_domain, '') = '')`

// qCountRulesByDeviceGrouped is the per-device count used by the
// /my/exit-rules usage panel (one row per device).
const qCountRulesByDeviceGrouped = `SELECT device_id, COUNT(*) FROM device_rules WHERE user_id = $1 AND enabled = 1 AND (target_type != 'subnet' OR COALESCE(parent_domain, '') = '') GROUP BY device_id`

// ---------------------------------------------------------------
// preauth_keys  —  v0.25 migration
//   id                   INTEGER PRIMARY KEY AUTOINCREMENT
//   user_id              INTEGER NOT NULL
//   key                  TEXT NOT NULL UNIQUE
//   headscale_preauth_id TEXT DEFAULT ''
//   reusable             INTEGER NOT NULL DEFAULT 0
//   used                 INTEGER NOT NULL DEFAULT 0
//   expires_at           INTEGER DEFAULT 0
//   created_at           INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	qSelectPreauthByUser         = `SELECT id, COALESCE(headscale_preauth_id, ''), used, COALESCE(expires_at, 0) FROM preauth_keys WHERE user_id = $1`
	qSelectPreauthByUserDetailed = `SELECT id, key, used, COALESCE(expires_at, 0), created_at, COALESCE(headscale_preauth_id, '') FROM preauth_keys WHERE user_id = $1 ORDER BY created_at DESC`
	qSelectPreauthByID           = `SELECT used, COALESCE(expires_at, 0), COALESCE(headscale_preauth_id, '') FROM preauth_keys WHERE id = $1 AND user_id = $2`
	// qSelectPreauthFullByID returns every column for a single row
	// scoped to (id, user_id). Used by GetPreauthKeyByID for the
	// /my/keys/{id}/expire flow which needs headscale_preauth_id
	// to call headscale.ExpirePreauthKey. qSelectPreauthByID is
	// the legacy 3-column variant kept for any future lightweight
	// callers.
	//
	// 2026-07-11: COALESCE wraps the two nullable columns
	// (headscale_preauth_id, expires_at) so the helper can scan
	// into plain string / int64. The live DB schema (legacy
	// bootstrap, not v0.25's CREATE) declares both columns as
	// nullable; COALESCE normalizes NULL → '' / 0 and lets the
	// single helper serve both fresh DBs (NOT NULL DEFAULT) and
	// the live install.
	qSelectPreauthFullByID         = `SELECT id, user_id, key, COALESCE(headscale_preauth_id, ''), used, COALESCE(expires_at, 0), created_at FROM preauth_keys WHERE id = $1 AND user_id = $2`
	qInsertPreauthKey              = `INSERT INTO preauth_keys (user_id, key, expires_at, headscale_preauth_id) VALUES ($1, $2, $3, $4) RETURNING id`
	qSelectExpiringPreauthKeys     = `SELECT id, user_id, key, headscale_preauth_id, expires_at, created_at, reusable, used FROM preauth_keys WHERE used = 0 AND expires_at > 0 AND expires_at <= $1 ORDER BY expires_at ASC`
	qMarkPreauthKeyNotified        = `UPDATE preauth_keys SET notified_at = $2 WHERE id = $1`
	qResetPreauthKeyNotified       = `UPDATE preauth_keys SET notified_at = 0 WHERE id = $1`
	qInsertNotification            = `INSERT INTO notifications (user_id, type, severity, title, body, link, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`
	qListNotificationsByUser       = `SELECT id, user_id, type, severity, title, body, link, created_at, read_at FROM notifications WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2`
	qListUnreadNotificationsByUser = `SELECT id, user_id, type, severity, title, body, link, created_at, read_at FROM notifications WHERE user_id = $1 AND read_at = 0 ORDER BY created_at DESC LIMIT $2`
	// B392 (2026-10-16): the /my/notifications page paginates in SQL. Pre-B392 the handler loaded
	// a fixed number of rows into memory and sliced them, and the two db helpers silently rewrote
	// any limit > 100 to 50, so "N total" was wrong as soon as the table held more than that and
	// every page past the second rendered the "you have no notifications" empty state while the
	// rows were still in the table.
	//
	// Both filters are optional and live in SQL: $2 = 0 means "all rows" (1 = unread only), $3 =
	// '' means "any severity". They are optional conditions rather than separate queries so the
	// page, the total and the "has next" decision can never disagree, and each $N appears twice
	// at most — legal on both drivers because pgx keys on the HIGHEST placeholder number and
	// modernc.org/sqlite binds $N by ordinal (see internal/db/placeholders.go).
	qListNotificationsFiltered  = `SELECT id, user_id, type, severity, title, body, link, created_at, read_at FROM notifications WHERE user_id = $1 AND ($2 = 0 OR read_at = 0) AND ($3 = '' OR severity = $3) ORDER BY created_at DESC, id DESC LIMIT $4 OFFSET $5`
	qCountNotificationsFiltered = `SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND ($2 = 0 OR read_at = 0) AND ($3 = '' OR severity = $3)`
	qCountUnreadNotifications   = `SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND read_at = 0`
	qMarkNotificationRead       = `UPDATE notifications SET read_at = $1 WHERE id = $2 AND user_id = $3 AND read_at = 0`
	qMarkAllNotificationsRead   = `UPDATE notifications SET read_at = $1 WHERE user_id = $2 AND read_at = 0`
	qDeleteNotificationsForUser = `DELETE FROM notifications WHERE user_id = $1`
	qUpdatePreauthExpires       = `UPDATE preauth_keys SET expires_at = $1 WHERE id = $2 AND user_id = $3`
	qMarkPreauthUsed            = `UPDATE preauth_keys SET used = 1 WHERE headscale_preauth_id = $1 AND used = 0`
	qDeletePreauthByUser        = `DELETE FROM preauth_keys WHERE user_id = $1`
	// B159 (v1.5.0): bulk-cleanup helper. Removes
	// every (used=0, expires_at>0, expires_at<=now)
	// row for one user. Used keys are NEVER deleted
	// (they're audit history). Never-expiring keys
	// (expires_at=0) are NEVER deleted (they have no
	// expiry to clean up).
	qDeleteExpiredUnusedPreauthByUser = `DELETE FROM preauth_keys WHERE user_id = $1 AND used = 0 AND expires_at > 0 AND expires_at <= $2`
	// B159 (v1.5.0): counter for the cleanup button
	// visibility ("Clean up expired (N)" — only
	// shown when N>0). Same WHERE clause as the
	// DELETE so the count and the action are
	// always consistent.
	qCountExpiredUnusedPreauthByUser = `SELECT COUNT(*) FROM preauth_keys WHERE user_id = $1 AND used = 0 AND expires_at > 0 AND expires_at <= $2`
)

// ---------------------------------------------------------------
// node_owner_map  —  v0.25 migration (originally; later v0.28 widened
//                   with tag/tagged_by/tagged_at columns — see migrations)
//   node_id         TEXT PRIMARY KEY
//   user_id         INTEGER NOT NULL
//   username        TEXT DEFAULT ''
//   attributed_at   INTEGER DEFAULT (strftime('%s','now'))
//   tag             TEXT DEFAULT ''                  -- tag:private | tag:public | ...
//   tagged_by_user_id INTEGER DEFAULT 0
//   tagged_at       INTEGER DEFAULT 0
// ---------------------------------------------------------------

const (
	qSelectNodeOwnerByUsername = `SELECT node_id FROM node_owner_map WHERE username = $1`
	qSelectNodeOwnerByNodeID   = `SELECT node_id FROM node_owner_map WHERE node_id = $1 AND username = $2`
	qDeleteNodeOwnerByID       = `DELETE FROM node_owner_map WHERE node_id = $1 AND username = $2`
	qDeleteNodeOwnerByNodeTag  = `DELETE FROM node_owner_map WHERE node_id = $1 AND tag = $2`
	// qDeleteNodeOwnerByNodeIDOnly deletes ALL rows for a given
	// node_id regardless of tag or username. Used by
	// devicedelete.Delete (B171+) which doesn't have a fixed
	// username/tag (the reregister path uses the user's tag, the
	// admin-delete path uses whatever tag was on the row). The
	// existing qDeleteNodeOwnerByID / qDeleteNodeOwnerByNodeTag
	// require either username or tag to match, which silently
	// skipped deletion when tag was passed as "" — the B171 bug
	// the live e2e (scripts/b_mod_reregister_live.sh) caught on
	// 2026-09-14.
	qDeleteNodeOwnerByNodeIDOnly = `DELETE FROM node_owner_map WHERE node_id = $1`
	qCountNodeOwnerByNodeUser    = `SELECT COUNT(*) FROM node_owner_map WHERE node_id = $1 AND username = $2`
	// 2026-09-18: qInsertOrReplaceNodeOwner / qUpdateNodeOwnerTag moved
	// OUT of this const block — they embed the "current UNIX timestamp"
	// fragment, which is now dialect-dependent (see now_unix.go) and
	// therefore cannot be evaluated at package init. They are functions
	// directly below.
)

// qInsertOrReplaceNodeOwner upserts a node_owner_map row, stamping
// tagged_at with the backend-appropriate "now" expression.
//
// Converted from a const to a func on 2026-09-18: as a const it was
// evaluated at package init, i.e. BEFORE any connection was opened, so
// it always embedded the PostgreSQL EXTRACT(EPOCH ...) form and failed
// on SQLite with `near "FROM": syntax error`. This is the write path the
// node-ownership backfill uses, so the failure silently broke the
// device↔user attribution that pre-auth keys rely on.
func qInsertOrReplaceNodeOwner() string {
	return `INSERT INTO node_owner_map (node_id, headscale_user_id, username, tag, tagged_by_user_id, tagged_at) VALUES ($1, $2, $3, $4, $5, ` + nowUnixSQL() + `) ON CONFLICT(node_id) DO UPDATE SET headscale_user_id = excluded.headscale_user_id, username = excluded.username, tag = excluded.tag, tagged_by_user_id = excluded.tagged_by_user_id, tagged_at = excluded.tagged_at`
}

// qUpdateNodeOwnerTag re-stamps a node_owner_map row when a device is
// renamed. Same const→func conversion and same rationale as
// qInsertOrReplaceNodeOwner above.
func qUpdateNodeOwnerTag() string {
	return `UPDATE node_owner_map SET tag = $1, tagged_by_user_id = $2, tagged_at = ` + nowUnixSQL() + ` WHERE node_id = $3 AND username = $4`
}

// ---------------------------------------------------------------
// personal_api_tokens  —  v0.23 migration
//   id            INTEGER PRIMARY KEY AUTOINCREMENT
//   user_id       INTEGER NOT NULL
//   token_hash    TEXT NOT NULL UNIQUE
//   label         TEXT NOT NULL DEFAULT ''
//   last_used_at  INTEGER DEFAULT 0
//   created_at    INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	qSelectAllAPITokensForLookup  = `SELECT pt.user_id, pu.username, pu.is_admin, pt.token_hash, pt.expires_at FROM personal_api_tokens pt JOIN portal_users pu ON pu.id = pt.user_id`
	qSelectAPITokensByUser        = `SELECT id, label, last_used_at, created_at, expires_at, auto_rotate FROM personal_api_tokens WHERE user_id = $1 ORDER BY created_at DESC`
	qInsertAPIToken               = `INSERT INTO personal_api_tokens (user_id, token_hash, label, expires_at, auto_rotate) VALUES ($1, $2, $3, $4, $5) RETURNING id`
	qDeleteAPITokenByUser         = `DELETE FROM personal_api_tokens WHERE id = $1 AND user_id = $2`
	qUpdateAPITokenExpiryByUser   = `UPDATE personal_api_tokens SET expires_at = $3 WHERE id = $1 AND user_id = $2`
	qUpdateAPITokenExpiryByID     = `UPDATE personal_api_tokens SET expires_at = $2 WHERE id = $1`
	qSelectAPITokensForAutoRotate = `SELECT id, user_id, label, expires_at FROM personal_api_tokens WHERE auto_rotate = 1 AND expires_at > 0 AND expires_at <= $1 ORDER BY expires_at ASC`
	qDeleteAPITokensByUserID      = `DELETE FROM personal_api_tokens WHERE user_id = $1`
	qTouchAPITokenLastUsed        = `UPDATE personal_api_tokens SET last_used_at = strftime('%s', 'now') WHERE token_hash = $1`
)

// ---------------------------------------------------------------
// telegram_bindings  —  v0.29 migration
//   chat_id           INTEGER PRIMARY KEY
//   portal_user_id    INTEGER NOT NULL
//   is_admin          INTEGER NOT NULL DEFAULT 0
//   bound_at          INTEGER NOT NULL DEFAULT (strftime('%s','now'))
//   bound_by_user_id  INTEGER NOT NULL DEFAULT 0
// ---------------------------------------------------------------

const (
	qSelectTelegramBindingByChatID = `SELECT chat_id, portal_user_id, is_admin, bound_at, bound_by_user_id, lang FROM telegram_bindings WHERE chat_id = $1`
	qSelectTelegramBindingByUser   = `SELECT chat_id, portal_user_id, is_admin, bound_at, bound_by_user_id, lang FROM telegram_bindings WHERE portal_user_id = $1`
	qSelectAllTelegramBindings     = `SELECT chat_id, portal_user_id, is_admin, bound_at, bound_by_user_id, lang FROM telegram_bindings ORDER BY bound_at DESC`
	// Этап 14 v5: lang is set ONLY on the INSERT branch of the
	// upsert. A re-bind (admin /bind rebinds an existing chat
	// to a different user) must NOT overwrite the lang the
	// user explicitly chose with /lang. The lang column still
	// appears in the INSERT for fresh binds (so auto-detect at
	// /login writes the right value the first time).
	qInsertTelegramBinding = `INSERT INTO telegram_bindings (chat_id, portal_user_id, is_admin, bound_by_user_id, lang) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT(chat_id) DO UPDATE SET portal_user_id = excluded.portal_user_id, is_admin = excluded.is_admin, bound_at = strftime('%s','now'), bound_by_user_id = excluded.bound_by_user_id`
	qUpdateTelegramBindingLang    = `UPDATE telegram_bindings SET lang = $1 WHERE chat_id = $2`
	qDeleteTelegramBindingByChat  = `DELETE FROM telegram_bindings WHERE chat_id = $1`
	qDeleteTelegramBindingsByUser = `DELETE FROM telegram_bindings WHERE portal_user_id = $1`
)

// ---------------------------------------------------------------
// telegram_login_tokens  —  v0.31
//   token            TEXT PRIMARY KEY
//   portal_user_id   INTEGER NOT NULL
//   created_at       INTEGER NOT NULL DEFAULT (strftime('%s','now'))
//   expires_at       INTEGER NOT NULL
//   used_at          INTEGER NOT NULL DEFAULT 0
//   used_by_chat_id  INTEGER NOT NULL DEFAULT 0
//   request_ip       TEXT    NOT NULL DEFAULT ''
//
// Этап 12 (2026-07-13): login-by-key. User generates a one-time
// token in /my/telegram, pastes it into the bot via /login, the bot
// UPSERTs the binding and marks the token used. Strict-mode gate
// in HandleCommand requires a binding row before letting the chat
// touch any portal data.
// ---------------------------------------------------------------

const (
	qInsertTelegramLoginToken = `INSERT INTO telegram_login_tokens
		(token, portal_user_id, created_at, expires_at, used_at, used_by_chat_id, request_ip)
		VALUES ($1, $2, strftime('%s','now'), $3, 0, 0, $4)`
	qSelectTelegramLoginToken = `SELECT token, portal_user_id, created_at, expires_at, used_at, used_by_chat_id, request_ip
		FROM telegram_login_tokens WHERE token = $1`
	qConsumeTelegramLoginToken = `UPDATE telegram_login_tokens
		SET used_at = strftime('%s','now'),
		    used_by_chat_id = $1
		WHERE token = $2 AND used_at = 0`
	qDeleteTelegramLoginToken             = `DELETE FROM telegram_login_tokens WHERE token = $1`
	qDeleteExpiredTelegramLoginTokens     = `DELETE FROM telegram_login_tokens WHERE expires_at < $1`
	qDeleteTelegramLoginTokensByUser      = `DELETE FROM telegram_login_tokens WHERE portal_user_id = $1`
	qCountActiveTelegramLoginTokensByUser = `SELECT COUNT(*) FROM telegram_login_tokens
		WHERE portal_user_id = $1 AND used_at = 0 AND expires_at > strftime('%s','now')`
	qListTelegramLoginTokensByUser = `SELECT token, portal_user_id, created_at, expires_at, used_at, used_by_chat_id, request_ip
		FROM telegram_login_tokens WHERE portal_user_id = $1
		ORDER BY created_at DESC LIMIT $2`
)

// ---------------------------------------------------------------
// telegram_rate_limit  —  v0.32
//   key     TEXT NOT NULL   "<scope>:<id>", e.g. "login:555"
//   action  TEXT NOT NULL DEFAULT ''  (reserved for future use)
//   ts      INTEGER NOT NULL  unix seconds
//
// Этап 13 (2026-07-13): replaces the in-memory loginAttempts
// map in internal/telegram. Atomic per attempt: one INSERT,
// one SELECT (count rows in the window). Survives restarts
// and works across instances.
// ---------------------------------------------------------------

const (
	qInsertTelegramRateLimit = `INSERT INTO telegram_rate_limit(key, action, ts)
		VALUES ($1, $2, $3)`
	qCountTelegramRateLimitInWindow = `SELECT COUNT(*) FROM telegram_rate_limit
		WHERE key = $1 AND ts >= $2`
	qDeleteTelegramRateLimitOlderThan = `DELETE FROM telegram_rate_limit WHERE ts < $1`
)

// ---------------------------------------------------------------
// exit_servers  —  v0.20 + v0.24
//   id                INTEGER PRIMARY KEY AUTOINCREMENT
//   node_id           TEXT NOT NULL UNIQUE
//   hostname          TEXT NOT NULL
//   tailscale_ip      TEXT NOT NULL DEFAULT ''
//   ssh_target        TEXT NOT NULL DEFAULT ''             v0.24
//   ssh_key_path      TEXT NOT NULL DEFAULT ''             v0.24
//   description       TEXT DEFAULT ''
//   accept_routes     INTEGER DEFAULT 1
//   enabled           INTEGER DEFAULT 1
//   created_at        INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

const (
	// qSelectAllExitServers is the row shape used by db.ListExitServers.
	// v0.33.1.33 B85: also returns ssh_port (the per-row non-default
	// SSH port for the B81 auto-fallback) — see the ExitServer.SSHPort
	// field comment for the contract.
	// B538: ipv6_uplink is the relay's tri-state IPv6 verdict (see ExitServer.IPv6Uplink);
	// COALESCE keeps a pre-v0.86 row readable as "unknown" instead of failing the scan.
	qSelectAllExitServers = `SELECT id, node_id, hostname, tailscale_ip, ssh_target, ssh_key_path, COALESCE(ssh_port, ''), enabled, COALESCE(description, ''), accept_routes, COALESCE(ipv6_uplink, -1) FROM exit_servers ORDER BY hostname`
	// qSelectAcceptRoutesByHost powers db.LookupExitServerAcceptRoutes.
	qSelectAcceptRoutesByHost = `SELECT accept_routes FROM exit_servers WHERE hostname = $1 LIMIT 1`
	// qSelectExitServerSSH powers db.LookupExitServerSSH. Returns the
	// per-row ssh_target + ssh_key_path so the v0.33.1 SetAdvertisedRoutes
	// call can SSH to the right host:port as the right user with the right
	// key (the previous hard-coded `-F /home/admin/.ssh/config` only worked
	// for one operator on one machine).
	qSelectExitServerSSH = `SELECT COALESCE(ssh_target, ''), COALESCE(ssh_key_path, '') FROM exit_servers WHERE hostname = $1 LIMIT 1`
	// qSelectExitServerSSHTarget powers db.LookupExitServerSSHTarget.
	// v0.33.1.29 B81: returns BOTH ssh_target AND tailscale_ip so the
	// helper can implement the fallback chain in Go (the chain is
	// stored ssh_target → "root@<tailscale_ip>" → ""). v0.33.1.33
	// B85: also returns ssh_port so the B81 auto-fallback can
	// append a ":<port>" suffix when the operator has set a
	// non-default SSH port on the exit-node (the exit-node may
	// not be running sshd on 22, e.g. moved to 2222 for security).
	qSelectExitServerSSHTarget = `SELECT COALESCE(ssh_target, ''), COALESCE(tailscale_ip, ''), COALESCE(ssh_port, '') FROM exit_servers WHERE hostname = $1 LIMIT 1`
	// qInsertOrReplaceExitServer powers db.UpsertExitServer.
	// v0.33.1.33 B85: also writes ssh_port so the B81 auto-fallback
	// can append ":<port>" to "root@<tailscale_ip>". The COALESCE
	// in the ON CONFLICT branch isn't needed (excluded.ssh_port is
	// the value we just inserted, never NULL), but keeping the
	// form consistent with the row read.
	qInsertOrReplaceExitServer = `INSERT INTO exit_servers (node_id, hostname, ssh_target, ssh_key_path, description, ssh_port, accept_routes) VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT(node_id) DO UPDATE SET hostname = excluded.hostname, ssh_target = excluded.ssh_target, ssh_key_path = excluded.ssh_key_path, description = excluded.description, ssh_port = excluded.ssh_port, accept_routes = excluded.accept_routes`
	// qDeleteExitServerByNodeID powers db.DeleteExitServerByNodeID.
	qDeleteExitServerByNodeID = `DELETE FROM exit_servers WHERE node_id = $1`
	// qInsertExitServerOnDiscovery powers db.InsertIgnoreExitServerOnDiscovery.
	qInsertExitServerOnDiscovery = `INSERT INTO exit_servers (node_id, hostname, tailscale_ip) VALUES ($1, $2, $3) ON CONFLICT(node_id) DO NOTHING`
	// qUpdateExitServerAcceptRoutes powers db.SetExitServerAcceptRoutes.
	// v1.4.0 B140: per-row accept_routes toggle on /admin/exit-nodes.
	// Updates just the accept_routes column (1=true, -1=false, 0=default)
	// without touching any other column. The pre-B140 admin UI had no
	// way to change this value after the initial node add — the form
	// in PostAdminExitNodesAdd was the only entry point, and editing
	// any other field via the row's actions column would NOT update
	// accept_routes (UpsertExitServer would, but the per-row buttons
	// don't call it for the accept_routes use case).
	qUpdateExitServerAcceptRoutes = `UPDATE exit_servers SET accept_routes = $1 WHERE node_id = $2`
	// qSelectExitServerNodeIDByNodeID powers db.GetExitServerNodeID.
	// Returns the node_id for a given node_id (the lookup is used
	// to validate the row exists before attempting an UPDATE — gives
	// a clear 404 error instead of a silent no-op on missing rows).
	qSelectExitServerByNodeID = `SELECT COALESCE(hostname, '') FROM exit_servers WHERE node_id = $1 LIMIT 1`
)

// ---------------------------------------------------------------
// global_settings  —  v0.21 migration
//   key          TEXT PRIMARY KEY
//   value        TEXT NOT NULL DEFAULT ''
//   updated_at   INTEGER DEFAULT (strftime('%s','now'))
// ---------------------------------------------------------------

// ---------------------------------------------------------------
// node_owner_map JOIN portal_users  —  v0.28.0 per-device ACL tag
//   tag         TEXT  format: "tag:dev-<username>-<hostname>"
// ---------------------------------------------------------------

// v0.28.0: query returns the per-device ACL tag for every
// row in node_owner_map joined with portal_users. planeURL
// filter on the user side is a TODO for the per-plane
// refactor (currently every device lives in the global
// headscale, so the filter is a no-op for production).
// Argument list: 4 × planeURL (one for the per-user subquery,
// one for shared/mesh — kept for parity with the other
// per-plane helpers; not used yet).
//
// B265 (2026-09-19) — LOWER(nom.hostname). The tag that is actually
// APPLIED to a node is minted lowercased
// (nodeownership.go: `fmt.Sprintf("tag:dev-%s-%s", portalUsername,
// strings.ToLower(n.Hostname))`, B176/B177). node_owner_map.hostname
// keeps the node's original case, so on any deployment with an
// uppercase hostname this query produced a GHOST tag
// (`tag:dev-user-MyLaptop`) that the node does not carry — and the
// per-device grants, the loose autogroup:internet grants and the
// tagOwners entry were all emitted for that ghost tag, i.e. the device
// matched no grant at all and was silently BLOCKED. The live reference
// VM happens to have all-lowercase hostnames, so this was latent.
const qSelectPerUserDeviceTags = `SELECT pu.username, LOWER(nom.hostname),
         'tag:dev-' || pu.username || '-' || LOWER(nom.hostname) AS tag
  FROM node_owner_map nom
  JOIN portal_users pu ON nom.username = pu.username
 WHERE nom.hostname != ''
   AND nom.username != ''
 ORDER BY pu.username, LOWER(nom.hostname)`
