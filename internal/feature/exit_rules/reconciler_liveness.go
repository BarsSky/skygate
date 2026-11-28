package exit_rules

import (
	"database/sql"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"skygate/internal/db"
	"skygate/internal/monitoring"
	"skygate/internal/prefixowner"
)

// PreferredExitReconcilerLive reports whether the
// reconciler should write changes (true) or only log
// the changes it would make (false). Reads
// SKYGATE_PREFERRED_RECONCILER_LIVE from the env on each
// call so the operator can flip the switch at runtime
// without a redeploy.
//
// 2026-09-04: v1.5.2 (B237.7) — default flipped to TRUE
// (auto-reconcile ON). The original default was false
// (DRY-RUN) so a misconfigured operator couldn't
// accidentally clobber manual device_exit_node_prefs
// rows. But the B237.7 root cause was the opposite:
// the operator never flipped live=true, so for ~24h
// cyborg+basic were without prefs (their device_rules
// said emilia, but no `via:` clause reached headscale —
// the YouTube rules were decorative). The new default
// is the safe choice: auto-reconcile does the right
// thing (only writes the unanimity-derived tag, never
// overwrites a manual pref without flagging it).
// Operators who want dry-run can still set
// SKYGATE_PREFERRED_RECONCILER_LIVE=false to opt out
// (re-read on every tick, no redeploy needed).
//
// 2026-09-03: v1.5.2 (B229) — original default false.
func PreferredExitReconcilerLive() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SKYGATE_PREFERRED_RECONCILER_LIVE")))
	if v == "false" || v == "0" || v == "no" || v == "off" {
		return false
	}
	// Default: true (LIVE). The opt-out above is the
	// only way to disable it; an unset / unknown /
	// "yes" / "1" / "true" env var all keep
	// auto-reconcile on.
	return true
}

// alertThrottle per (hostname, reason) — rate-limit the
// Telegram alerter to 1 per hostname per 1h (so a
// 100-device bulk reconcile doesn't spam the operator).
// Mirrors the B227 (B77 tag-autoupdate) alert throttle.
//
// 2026-09-03: v1.5.2 (B229).
var (
	alertThrottleMu sync.Mutex
	alertThrottle   = make(map[string]time.Time)
)

const alertThrottleWindow = 1 * time.Hour

// shouldAlert returns true iff no alert was sent for the
// given (hostname, reason) key in the last
// alertThrottleWindow. Updates the timestamp on the
// first call.
//
// 2026-09-03: v1.5.2 (B229).
func shouldAlert(hostname, reason string, now time.Time) bool {
	key := hostname + "\x00" + reason
	alertThrottleMu.Lock()
	defer alertThrottleMu.Unlock()
	last, seen := alertThrottle[key]
	if seen && now.Sub(last) < alertThrottleWindow {
		return false
	}
	alertThrottle[key] = now
	return true
}

// ResetAlertThrottle clears the in-memory alert throttle.
// Test-only — production code never calls this.
//
// 2026-09-03: v1.5.2 (B229).
func ResetAlertThrottle() {
	alertThrottleMu.Lock()
	alertThrottle = make(map[string]time.Time)
	alertThrottleMu.Unlock()
}

// ReconcilerNotifier is the minimal interface the
// reconciler needs to send rate-limited Telegram alerts.
// Mirrors the B225 (`sendFailoverAlert`) and B227
// (`AlertSink`) patterns. Production code passes
// `*telegram.RealNotifier` (structurally satisfies the
// interface).
//
// 2026-09-03: v1.5.2 (B229).
type ReconcilerNotifier interface {
	SendAlert(text string) int64
}

// noopNotifier for tests + dry-run mode where the alerter
// isn't wired.
type noopNotifier struct{}

// SendAlert is the no-op implementation of
// ReconcilerNotifier. Returns 0 to match the production
// telegram.NoopNotifier contract.
//
// 2026-09-03: v1.5.2 (B229).
func (noopNotifier) SendAlert(string) int64 { return 0 }

// relayHealth is one relay's last health verdict as the B273 monitor recorded it.
//
// Known is false when `exit_node_health` has no row for the relay: "we have never
// measured this relay" is NOT "it is broken", and the difference decides whether the
// engine may rewrite a stored preference.
//
// B465 — AND "MEASURED" IS NOT "MEASURED NOW". A row can be hours old (a stalled
// monitor, a restored copy whose relays never connect to it, a paused host) while it
// still says `offline`; acting on it turns an old measurement into a current verdict
// about the operator's device. `Fresh` therefore answers a separate question — "is
// this verdict recent enough to draw a conclusion from?" — and PlanDevicePrefChange
// refuses to call a pin stale on the strength of a stale row (it reports
// `stale-pref-relay-unmeasured` instead, and says how old the measurement is).
type relayHealth struct {
	Known     bool
	Usable    bool // monitoring.ExitNodeUsable(state)
	State     string
	CheckedAt time.Time // exit_node_health.last_check_at
	Fresh     bool      // CheckedAt is within relayVerdictFreshFor of now
}

// relayVerdictFreshFor is how old a health row may be and still decide anything about a
// device. It is deliberately larger than the monitor's own interval
// (SKYGATE_EXIT_NODE_CHECK_INTERVAL, 5 min by default; 15 min is the admin page's
// re-probe floor) so a single skipped tick is not treated as staleness, and small
// enough that a row left over from a previous life of the process cannot masquerade as
// a measurement.
const relayVerdictFreshFor = 30 * time.Minute

// loadRelayHealth reads the health snapshot ONCE per reconcile pass, keyed by the
// lowercased relay hostname (the case the assignment table and node_owner_map use).
//
// B356 (2026-10-07). The predicate is monitoring.ExitNodeUsable — the SAME function
// the monitor derives `Healthy` from and B273 made the single source of truth for
// "can a device route internet through this relay right now?". Re-asking the
// question here with `state == "online"` would be a second health predicate, which
// is exactly what B273 exists to prevent (an untagged-but-working relay reads as
// usable, and would read as broken under a literal comparison).
func loadRelayHealth(d *sql.DB) map[string]relayHealth {
	rows, err := db.ListExitNodeHealth(d)
	if err != nil {
		log.Printf("preferred-reconciler: cannot read exit_node_health (%v) — the stale-preference repair is SKIPPED this pass; the ACL pin fallback still protects the devices", err)
		return nil
	}
	now := time.Now()
	out := make(map[string]relayHealth, len(rows))
	for _, h := range rows {
		host := strings.ToLower(strings.TrimSpace(h.Hostname))
		if host == "" {
			continue
		}
		rv := relayHealth{Known: true, Usable: monitoring.ExitNodeUsable(h.State), State: h.State, CheckedAt: h.LastCheckAt}
		// A zero LastCheckAt is "the row exists but carries no measurement": not fresh.
		if !h.LastCheckAt.IsZero() && now.Sub(h.LastCheckAt) <= relayVerdictFreshFor {
			rv.Fresh = true
		}
		out[host] = rv
	}
	return out
}

// pairKey is the (user, device) identity of one subject of the reconciler.
func pairKey(userID int64, hostname string) string {
	return itoa(userID) + "\x00" + strings.ToLower(strings.TrimSpace(hostname))
}

// loadOwnerTagByPrefix reads `prefix_owner` ONCE per reconcile pass, as
// prefix → owning relay TAG.
//
// B361 (2026-10-07). The tag (not the hostname) is the currency the ACL pin is
// written in, and the shape here is deliberately the same as
// `prefixowner.TagByPrefix` — the function the generator calls — so the
// reconciler's verdict and the generated policy cannot name different relays.
//
// The boolean is `false` when the table is EMPTY. That is not pedantry: an empty
// assignment table means "nobody has assigned anything yet", and the planner must
// treat it exactly as it treats a relay with no health row — as a question it
// cannot answer — rather than reporting every pinned device as owning nothing.
func loadOwnerTagByPrefix(d *sql.DB) (map[string]string, bool) {
	rows, err := d.Query(`SELECT prefix, exit_node_id FROM prefix_owner`)
	if err != nil {
		log.Printf("preferred-reconciler: cannot read prefix_owner (%v) — the no-rules ownership check is SKIPPED this pass; the ACL pin fallback still protects the devices", err)
		return nil, false
	}
	defer rows.Close()
	byHost := prefixowner.TagsByHost(d)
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
