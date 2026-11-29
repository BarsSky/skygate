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
	"database/sql"
	"log"
	"strings"

	"skygate/internal/db"
	"skygate/internal/prefixowner"
)

// prefStore is every database access the reconciler makes, in one place. The production
// implementation is sqlPrefStore; a test supplies its own.
type prefStore interface {
	ListAllPrefs() ([]db.DeviceExitNodePref, error)
	GetPref(userID int64, hostname string) (db.DeviceExitNodePref, error)
	SetPref(userID int64, hostname, tag string, setByUserID int64, viaEnabled bool) error
	DeletePref(userID int64, hostname string) error
	OwnerTagCounts(userID int64, hostname string) (map[string]int, error)
	NormalizeTag(hostname string) (string, error)
	ListRelayHealth() ([]db.ExitNodeHealth, error)
	OwnerTagsByPrefix() (map[string]string, bool)
	Audit(action, detail, targetType, targetID string) error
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
