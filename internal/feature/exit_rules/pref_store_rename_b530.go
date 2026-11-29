// pref_store_rename_b530.go — B530.1 (2026-11-29): the RENAME PASS's write, behind the same
// store but outside the reconciler's surface.
//
// WHY IT IS A SEPARATE FILE, and not simply part of pref_store_b530.go: B341's contract draws a
// line that predates this refactor — the PREFERENCE derivation (the reconciler) must never write
// `device_rules`, while the RENAME pass must: moving a preference without moving the rules that
// name the old hostname leaves the ACL emitting a `via=` pin that matches nothing
// (B-rename-rules, v1.5.45). reconciler_rename.go was excluded from `gosurface_reconciler` for
// that reason; the moment its transaction moved into the reconciler's store file, the exclusion
// had to move too. Keeping the write in its own file preserves the property the contract
// asserts instead of weakening the contract to fit the refactor.
package exit_rules

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// MigratePrefRows moves a preference from oldHost to newHost and cascades the rename into the
// denormalised device_rules columns, in ONE transaction (the B-rename-rules fix: a pref moved
// without its rules left the ACL emitting a via= pin that matched nothing). The three statements
// moved verbatim; the canonical tag is resolved by the caller (it needs NormalizeTag, which is
// this store's own method).
func (s sqlPrefStore) MigratePrefRows(ctx context.Context, userID int64, oldHost, newHost, canonicalTag string) (int64, error) {
	tx, err := s.d.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO device_exit_node_prefs
			(user_id, device_hostname, exit_node_tag, set_by_user_id, updated_at, via_enabled)
		VALUES ($1, $2, $3, 0, $4, 1)
		ON CONFLICT(user_id, device_hostname) DO UPDATE
			SET exit_node_tag = EXCLUDED.exit_node_tag,
			    via_enabled    = EXCLUDED.via_enabled,
			    updated_at     = EXCLUDED.updated_at
	`, userID, newHost, canonicalTag, time.Now().Unix()); err != nil {
		return 0, fmt.Errorf("upsert new: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM device_exit_node_prefs
		 WHERE user_id = $1 AND device_hostname = $2
	`, userID, oldHost); err != nil {
		return 0, fmt.Errorf("delete old: %w", err)
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE device_rules
		   SET exit_node_id   = $1,
		       device_hostname = COALESCE(NULLIF($2, ''), device_hostname)
		 WHERE user_id = $3
		   AND enabled = 1
		   AND (exit_node_id = $4 OR device_hostname = $4)
	`, newHost, newHost, userID, oldHost)
	if err != nil {
		return 0, fmt.Errorf("update device_rules: %w", err)
	}
	rulesAffected, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return rulesAffected, nil
}
