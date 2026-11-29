// pref_store_b530.go — B530 (2026-11-29): the DATA-LAYER BOUNDARY of the preferred-exit
// reconciler.
//
// WHY THIS FILE EXISTS
// --------------------
// The audit (docs/ROADMAP.md §8) measured 257 db.* call sites in internal/feature/exit_rules
// spread over 44 files, and named the reconciliation path as the slice where a boundary buys
// the most: it is the only part of the package that WRITES on a timer, and its decisions are
// pinned by fourteen contracts. Moving all 257 sites at once would be a rewrite nobody could
// review, so B530 moves ONE coherent reader/writer behind ONE interface and proves the seam
// with a fake.
//
// WHAT DOES NOT MOVE, AND WHY: `db.IsClassTag` is a pure predicate over a string — it asks
// whether a tag names a ROLE rather than a node, touches no database, and the planner calls it
// twice. A boundary that swallowed it would be a boundary over the `db` PACKAGE rather than
// over the data layer, and it would lie about what a test needs to fake.
//
// The interface speaks the reconciler's own vocabulary (a preference row, the owner tag counts,
// the health snapshot, one audit row, the prefix table) instead of being `*sql.DB` with extra
// steps: nine methods are enough to drive the whole apply tail without a database, which is
// exactly what TestB530_ApplyTailRunsAgainstAFakeStore does.
package exit_rules

import (
	"context"
	"database/sql"
	"log"
	"strings"

	"skygate/internal/db"
	"skygate/internal/prefixowner"
)

// prefStore is every database access the reconciler makes, in one place. The production
// implementation is sqlPrefStore; a test supplies its own.
//
// B530.1 (v1.5.286) closed the last gap: the pass's own AGGREGATE queries used to run on
// `s.dbc()` (and were frozen at 9 by contract row C). They are here now, expressed in DOMAIN
// values — a rule pair, a (relay, count) group, a preference row, a rename verdict's candidate
// list — never a `*sql.Rows`: a boundary that hands a row iterator to its caller is a boundary
// over the SQL package, not over the data layer.
type prefStore interface {
	// Preference rows.
	ListAllPrefs() ([]db.DeviceExitNodePref, error)
	GetPref(userID int64, hostname string) (db.DeviceExitNodePref, error)
	SetPref(userID int64, hostname, tag string, setByUserID int64, viaEnabled bool) error
	DeletePref(userID int64, hostname string) error

	// The subject set and its state.
	ListRulePairs(ctx context.Context) ([]rulePair, error)
	Username(ctx context.Context, userID int64) (string, error)
	CountPerUserPrefs(ctx context.Context) (int, error)
	RuleGroups(ctx context.Context, userID int64, hostname string) ([]ruleGroup, error)
	OwnerTagCounts(userID int64, hostname string) (map[string]int, error)

	// Relay identity and health.
	NormalizeTag(hostname string) (string, error)
	ListRelayHealth() ([]db.ExitNodeHealth, error)
	OwnerTagsByPrefix() (map[string]string, bool)

	// The rename pass.
	PrefsForRename(ctx context.Context) ([]prefRow, error)
	HasNodeOwnerRow(ctx context.Context, userID int64, hostname string) (bool, error)
	RenameCandidates(ctx context.Context, userID int64, tag, hostname string) ([]string, error)
	MigratePrefRows(ctx context.Context, userID int64, oldHost, newHost, canonicalTag string) (int64, error)

	// One audit row.
	Audit(action, detail, targetType, targetID string) error
}

// rulePair is one subject of the pass: a (user, device) pair that has at least one enabled rule.
type rulePair struct {
	userID   int64
	hostname string
}

// ruleGroup is one row of the dominant-relay aggregation: how many enabled rules name this relay.
// An EMPTY exitNodeID is a real group (the device's rules name no relay) and the caller must treat
// it as "not a relay" — the B341.1 lesson stays at the call site.
type ruleGroup struct {
	exitNodeID string
	count      int
}

// prefRow is the rename pass's input: a stored preference with a real hostname.
type prefRow struct {
	userID      int64
	hostname    string
	exitNodeTag string
}

// sqlPrefStore is the production implementation. Each method delegates, so the SQL stays where
// it already lives and this file stays a list of intentions rather than a second data layer.
type sqlPrefStore struct{ d *sql.DB }

func (s sqlPrefStore) ListAllPrefs() ([]db.DeviceExitNodePref, error) {
	return db.ListAllDeviceExitNodePrefs(s.d)
}

func (s sqlPrefStore) GetPref(userID int64, hostname string) (db.DeviceExitNodePref, error) {
	return db.GetDeviceExitNodePref(s.d, userID, hostname)
}

func (s sqlPrefStore) SetPref(userID int64, hostname, tag string, setByUserID int64, viaEnabled bool) error {
	return db.SetDeviceExitNodePref(s.d, userID, hostname, tag, setByUserID, viaEnabled)
}

func (s sqlPrefStore) DeletePref(userID int64, hostname string) error {
	return db.DeleteDeviceExitNodePref(s.d, userID, hostname)
}

func (s sqlPrefStore) OwnerTagCounts(userID int64, hostname string) (map[string]int, error) {
	return db.OwnerTagCountsForDeviceRules(s.d, userID, hostname)
}

func (s sqlPrefStore) NormalizeTag(hostname string) (string, error) {
	return db.NormalizeExitNodeTag(s.d, hostname)
}

func (s sqlPrefStore) ListRelayHealth() ([]db.ExitNodeHealth, error) {
	return db.ListExitNodeHealth(s.d)
}

// Audit writes the reconciler's one audit shape: actor is the system (userID 0, username
// "system"), and the caller supplies the action, the rendered detail and the target.
func (s sqlPrefStore) Audit(action, detail, targetType, targetID string) error {
	return db.AppendAuditLogWithTarget(s.d, 0, "system", action, detail, targetType, targetID)
}

// OwnerTagsByPrefix reads `prefix_owner` ONCE per reconcile pass, as prefix → owning relay TAG.
//
// Moved here VERBATIM from reconciler_liveness.go (B530): it is a database read, and the
// boundary is about WHERE reads happen, not about which of them happen to go through
// internal/db. The raw query and the prefixowner helper stay together because they answer one
// question.
//
// B361 (2026-10-07). The tag (not the hostname) is the currency the ACL pin is written in, and
// the shape here is deliberately the same as `prefixowner.TagByPrefix` — the function the
// generator calls — so the reconciler's verdict and the generated policy cannot name different
// relays.
//
// The boolean is `false` when the table is EMPTY. That is not pedantry: an empty assignment
// table means "nobody has assigned anything yet", and the planner must treat it exactly as it
// treats a relay with no health row — as a question it cannot answer — rather than reporting
// every pinned device as owning nothing.
func (s sqlPrefStore) OwnerTagsByPrefix() (map[string]string, bool) {
	rows, err := s.d.Query(`SELECT prefix, exit_node_id FROM prefix_owner`)
	if err != nil {
		log.Printf("preferred-reconciler: cannot read prefix_owner (%v) — the no-rules ownership check is SKIPPED this pass; the ACL pin fallback still protects the devices", err)
		return nil, false
	}
	defer rows.Close()
	byHost := prefixowner.TagsByHost(s.d)
	out := map[string]string{}
	n := 0
	for rows.Next() {
		var prefix, host string
		if rows.Scan(&prefix, &host) != nil || prefix == "" || host == "" {
			continue
		}
		n++
		if tag := byHost[strings.ToLower(strings.TrimSpace(host))]; tag != "" {
			out[prefix] = tag
		}
	}
	if n == 0 {
		return nil, false
	}
	return out, true
}

// --- the subject set and its state (B530.1) -----------------------------------

// ListRulePairs returns every (user, device) pair that has at least one ENABLED rule. Moved
// verbatim from the pass: the DISTINCT is the subject set, so it must not change shape.
func (s sqlPrefStore) ListRulePairs(ctx context.Context) ([]rulePair, error) {
	rows, err := s.d.QueryContext(ctx, `
		SELECT DISTINCT user_id, device_hostname
		  FROM device_rules
		 WHERE enabled = 1
		   AND device_hostname <> ''
		   AND user_id IS NOT NULL
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rulePair
	for rows.Next() {
		var p rulePair
		if err := rows.Scan(&p.userID, &p.hostname); err != nil {
			continue
		}
		if p.userID == 0 || p.hostname == "" {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// Username resolves the portal username the audit rows and the alerts name. An unknown id stays
// the empty string, exactly as the pass's ignored Scan error did.
func (s sqlPrefStore) Username(ctx context.Context, userID int64) (string, error) {
	var username string
	if err := s.d.QueryRowContext(ctx,
		`SELECT username FROM portal_users WHERE id = $1`, userID).Scan(&username); err != nil {
		return "", err
	}
	return username, nil
}

// CountPerUserPrefs answers the diagnostic "how many preferences are per-USER rows (hostname
// empty), which B229 does not manage". IT NEVER ANSWERED BEFORE: the pass called Scan without
// Next, so sql.Rows answered "Scan called without calling Next", the ignored error left the
// counter at 0, and the `n_skipped > 0` log line could not fire on any database. Fixed here by
// making the count a QueryRow — the diagnostic exists for a reason (those rows are managed by
// /my/exit-nodes, and a silent split of ownership is exactly what a log line is for).
func (s sqlPrefStore) CountPerUserPrefs(ctx context.Context) (int, error) {
	var n int
	if err := s.d.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM device_exit_node_prefs
		 WHERE device_hostname = '' OR device_hostname IS NULL
	`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// RuleGroups is the dominant-relay aggregation for one device. The CAST and the node_owner_map
// sub-select are the B319/B316 fixes and are pinned by contracts B319 (structural) and B341
// (the empty-group rule, which stays at the call site).
func (s sqlPrefStore) RuleGroups(ctx context.Context, userID int64, hostname string) ([]ruleGroup, error) {
	rows, err := s.d.QueryContext(ctx, `
		SELECT exit_node_id, COUNT(*)
		  FROM device_rules
		 WHERE user_id = $1
		   AND enabled = 1
		   AND (
		     device_hostname = $2
		     OR CAST(device_id AS TEXT) IN (
		       SELECT node_id FROM node_owner_map WHERE hostname = $2
		     )
		   )
		 GROUP BY exit_node_id
		 ORDER BY COUNT(*) DESC, exit_node_id ASC
	`, userID, hostname)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ruleGroup
	for rows.Next() {
		var g ruleGroup
		if err := rows.Scan(&g.exitNodeID, &g.count); err != nil {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

// --- the rename pass (B530.1) --------------------------------------------------

// PrefsForRename lists the stored preferences the rename pass classifies. It is NOT
// ListAllPrefs: that one joins portal_users (and therefore DROPS a preference whose user row is
// missing) and orders by username. The rename pass must see every row with a real hostname, so
// the statement moved here unchanged rather than being "simplified" into a different subject set.
func (s sqlPrefStore) PrefsForRename(ctx context.Context) ([]prefRow, error) {
	rows, err := s.d.QueryContext(ctx, `
		SELECT user_id, device_hostname, exit_node_tag
		  FROM device_exit_node_prefs
		 WHERE device_hostname <> '' AND device_hostname IS NOT NULL
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prefRow
	for rows.Next() {
		var p prefRow
		if err := rows.Scan(&p.userID, &p.hostname, &p.exitNodeTag); err != nil {
			continue
		}
		if p.userID == 0 || p.hostname == "" {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// HasNodeOwnerRow answers "does this (user, hostname) already have an ownership row?" — the first
// half of the rename classification (case-insensitive on hostname, following B175's backfill).
func (s sqlPrefStore) HasNodeOwnerRow(ctx context.Context, userID int64, hostname string) (bool, error) {
	var isPresent int
	if err := s.d.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM node_owner_map
		 WHERE tagged_by_user_id = $1 AND LOWER(hostname) = LOWER($2)
	`, userID, hostname).Scan(&isPresent); err != nil {
		return false, err
	}
	return isPresent > 0, nil
}

// RenameCandidates lists the hostnames of the same user carrying the same tag, excluding the
// current one — the second half of the classification. Ordering is part of the answer: the
// classifier takes CandidatesForRename[0] for a confident rename.
func (s sqlPrefStore) RenameCandidates(ctx context.Context, userID int64, tag, hostname string) ([]string, error) {
	rows, err := s.d.QueryContext(ctx, `
		SELECT hostname FROM node_owner_map
		 WHERE tagged_by_user_id = $1
		   AND tag = $2
		   AND LOWER(hostname) <> LOWER($3)
		 ORDER BY hostname
	`, userID, tag, hostname)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err == nil && h != "" {
			out = append(out, h)
		}
	}
	return out, nil
}

// prefStore returns the service's data-layer boundary. A test may set the unexported field to a
// fake; production always builds the SQL one from the LIVE handle — B210's DBSource keeps that
// handle changeable at runtime (a failover swaps it), so the store is built per call instead of
// cached.
func (s *Service) prefStore() prefStore {
	if s.prefs != nil {
		return s.prefs
	}
	return sqlPrefStore{d: s.dbc()}
}
