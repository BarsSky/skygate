// settings_store_b530.go — B530 step 2 (2026-11-29): the OVERRIDE-SETTINGS door of
// internal/prefixowner.
//
// WHY THIS FILE EXISTS
// --------------------
// The plan asks for "a narrow data-layer boundary in exit_rules/prefixowner". Step 1 did the
// exit_rules reconciler; this is the prefixowner half, and it is deliberately scoped to ONE
// concern rather than to the package. The operator's global override lives in three
// operations against `global_settings` — read the value, write it, and read WHEN it was last
// written — and all three are reached from the same two flows (the assignment pass and the
// panel). That is the seam worth drawing, because it is the state an operator changes and the
// state a test wants to script.
//
// WHAT DOES NOT MOVE, AND WHY: the assignment ENGINE's reads (`LoadClaims`, `LoadExisting`, the
// would-be projection) are a different concern and stay where they are. A "boundary" that
// wrapped `*sql.DB` with nine more methods would be a rename with extra steps, and the plan is
// explicit that B530 moves small coherent slices rather than 257 call sites at once.
//
// WHY THE RAW TIMESTAMP QUERY IS HERE even though it does not call internal/db: the rule is
// where the DATA ACCESS happens, not which package it happens to call. `ForceRelaySetAt` read
// `global_settings.updated_at` with its own SQL in reservation_b360.go; the read moved, the
// statement did not change. Same reasoning as OwnerTagsByPrefix in step 1.
package prefixowner

import (
	"database/sql"
	"strconv"
	"strings"
	"time"

	"skygate/internal/db"
)

// settingsStore is the global_settings surface the override needs: the value, the write, and
// the row's timestamp.
type settingsStore interface {
	Get(key, def string) (string, error)
	Set(key, value string) error
	UpdatedAt(key string) (time.Time, bool)
	GetManyPrefix(prefix string) (map[string]string, error)
}

// dbSettings is the production implementation. Get/Set delegate to internal/db; UpdatedAt
// carries the one raw statement verbatim from ForceRelaySetAt.
type dbSettings struct{ d *sql.DB }

func (s dbSettings) Get(key, def string) (string, error) {
	return db.GetGlobalSetting(s.d, key, def)
}

func (s dbSettings) Set(key, value string) error {
	return db.SetGlobalSetting(s.d, key, value)
}

// UpdatedAt returns when the row was last written, from `global_settings.updated_at`. `false`
// means "no row, no timestamp, or the read failed" — the same three cases the caller had
// before, and deliberately not distinguished: a missing timestamp is not a claim about the
// setting's value.
func (s dbSettings) UpdatedAt(key string) (time.Time, bool) {
	if s.d == nil {
		return time.Time{}, false
	}
	var ts int64
	if err := s.d.QueryRow(`SELECT COALESCE(updated_at,0) FROM global_settings WHERE key = $1`,
		key).Scan(&ts); err != nil || ts <= 0 {
		return time.Time{}, false
	}
	return time.Unix(ts, 0).UTC(), true
}

// GetManyPrefix returns every key that starts with prefix, with its value. It is the batch read
// ProvenRelays performs (keys `relay_apply_state:<relay>`); the "<unix>|ok" PARSING stays in
// reservation_b360.go, because that is a B309 rule about evidence, not a database question.
func (s dbSettings) GetManyPrefix(prefix string) (map[string]string, error) {
	rows, err := s.d.Query(`SELECT key, COALESCE(value,'') FROM global_settings WHERE key LIKE $1`,
		prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if rows.Scan(&key, &value) != nil {
			continue
		}
		out[key] = value
	}
	return out, nil
}

// forceRelayFrom is the body ForceRelay always had: an unreadable setting means "no override",
// never a panic and never a stale value.
func forceRelayFrom(st settingsStore) string {
	v, err := st.Get(forceRelaySettingKey, "")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

// setForceRelayFrom stores (or clears, with an empty relay) the override.
func setForceRelayFrom(st settingsStore, relay string) error {
	return st.Set(forceRelaySettingKey, strings.TrimSpace(relay))
}

// forceRelaySetAtFrom is the timestamp read through the same door.
func forceRelaySetAtFrom(st settingsStore) (time.Time, bool) {
	return st.UpdatedAt(forceRelaySettingKey)
}

// overrideWarnedRecently answers the "have we already logged this window?" question from the
// store, so the rate limit can be driven by a fake instead of a database. A timestamp that does
// not parse is NOT "recent": a corrupt value must not silence a warning forever.
func overrideWarnedRecently(st settingsStore, now time.Time) bool {
	last, err := st.Get(overrideWarnedKey, "")
	if err != nil {
		return false
	}
	lastAt, perr := strconv.ParseInt(strings.TrimSpace(last), 10, 64)
	if perr != nil {
		return false
	}
	return now.Unix()-lastAt < int64(OverrideWarnWindow.Seconds())
}
