package exit_rules

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"skygate/internal/db"
	"skygate/internal/localtime"
)

// applyReconcilerChange writes (live mode) or logs
// (dry-run mode) the planned change. Side effects:
//   - audit_log row (system actor: userID=0,
//     username="system", target_type="headscale_node",
//     target_id=hostname) for live create + update.
//   - Telegram alert (rate-limited per
//     (hostname, reason)) for live create + update.
//
// 2026-09-03: v1.5.2 (B229).
//
// B356 (2026-10-07): the stale-preference family (`stale-pref-*`) is not a plain
// log-only skip. These are the states where a device is PINNED to a relay that
// cannot serve it — the operator's report was that "nothing re-pointed them and no
// page or log said so". So a B356 skip is logged (named reason), audited and
// notified; a B356 MOVE goes through the ordinary update path and therefore already
// has all three.
//
// The audit row and the notification share ONE throttle slot per (device, reason)
// per hour, so a state that persists across ticks is reported once an hour instead
// of filling audit_log — the same `shouldAlert` window the B229/B227 alerters use.
func (s *Service) applyReconcilerChange(ctx context.Context, ch *ReconcilerChange, live bool, n ReconcilerNotifier) {
	// Skip-changes: log only, no write. B341: the REASON is printed — a skip is
	// the operator's only signal for "this device has rules and no preference",
	// and the old fixed sentence ("N rules point at M distinct exit_nodes") was
	// wrong for the new reasons, where there is no relay to point at.
	if ch.Action == "skip" {
		log.Printf("preferred-reconciler: SKIP %s/%s — reason=%s rules=%d distinct_relays=%d most=%q relay_state=%q. Needs manual review.",
			ch.Username, ch.DeviceHostname, ch.Reason, ch.RuleCount, ch.DistinctExitNodesOrZero(), ch.NewTag, ch.RelayState)
		if strings.HasPrefix(ch.Reason, "stale-pref-") {
			s.reportStalePref(ch, live, n)
		}
		return
	}
	// Dry-run: log only.
	if !live {
		switch ch.Action {
		case "create":
			log.Printf("preferred-reconciler: DRY-RUN would CREATE %s/%s → %s (via_enabled=%t) (%d rules)",
				ch.Username, ch.DeviceHostname, ch.NewTag, ch.ViaEnabled, ch.RuleCount)
		case "update":
			log.Printf("preferred-reconciler: DRY-RUN would UPDATE %s/%s: %s → %s (via_enabled=%t) (%s)",
				ch.Username, ch.DeviceHostname, ch.OldTag, ch.NewTag, ch.ViaEnabled, ch.Reason)
		case "clear":
			log.Printf("preferred-reconciler: DRY-RUN would CLEAR %s/%s: drops the class-tag preference %s (%s)",
				ch.Username, ch.DeviceHostname, ch.OldTag, ch.Reason)
		}
		return
	}
	// Live mode: write + audit + alert.
	switch ch.Action {
	case "create":
		// B399: the flag comes from the plan (true for a derived create), not from a
		// literal here, so a future decision has one place to change.
		if err := db.SetDeviceExitNodePref(s.dbc(), ch.UserID, ch.DeviceHostname, ch.NewTag, 0, ch.ViaEnabled); err != nil {
			log.Printf("preferred-reconciler: CREATE %s/%s → %s FAILED: %v", ch.Username, ch.DeviceHostname, ch.NewTag, err)
			return
		}
		_ = db.AppendAuditLogWithTarget(s.dbc(), 0, "system",
			"preferred_exit_reconciled",
			fmt.Sprintf("CREATE pref hostname=%s user=%s tag=%s via=%d reason=%s rules=%d",
				ch.DeviceHostname, ch.Username, ch.NewTag, viaIntOf(ch.ViaEnabled), ch.Reason, ch.RuleCount),
			"headscale_node", ch.DeviceHostname)
		log.Printf("preferred-reconciler: CREATE %s/%s → %s (via_enabled=%t, %d rules)",
			ch.Username, ch.DeviceHostname, ch.NewTag, ch.ViaEnabled, ch.RuleCount)
		if shouldAlert(ch.DeviceHostname, "create", time.Now()) {
			sendPreferredExitAlert(n, PreferredExitAlertInput{
				Action: PrefActionCreate, Hostname: ch.DeviceHostname, Username: ch.Username,
				NewTag: ch.NewTag, Reason: ch.Reason, Rules: int64(ch.RuleCount),
				UserID: ch.UserID, ViaEnabled: ch.ViaEnabled,
			})
		}
		s.reapplyACLAfterPrefWrite("create", ch)
	case "update":
		// B399: `ch.ViaEnabled` carries the EXISTING row's strict flag forward. This
		// used to hardcode `true`, so re-pointing a device silently re-enabled a pin
		// the operator had switched off — «отключаю strict mode … он ставиться
		// обратно». Re-pointing a relay is not permission to change that flag.
		if err := db.SetDeviceExitNodePref(s.dbc(), ch.UserID, ch.DeviceHostname, ch.NewTag, 0, ch.ViaEnabled); err != nil {
			log.Printf("preferred-reconciler: UPDATE %s/%s: %s → %s FAILED: %v",
				ch.Username, ch.DeviceHostname, ch.OldTag, ch.NewTag, err)
			return
		}
		_ = db.AppendAuditLogWithTarget(s.dbc(), 0, "system",
			"preferred_exit_reconciled",
			fmt.Sprintf("UPDATE pref hostname=%s user=%s tag: %s → %s reason=%s",
				ch.DeviceHostname, ch.Username, ch.OldTag, ch.NewTag, ch.Reason),
			"headscale_node", ch.DeviceHostname)
		log.Printf("preferred-reconciler: UPDATE %s/%s: %s → %s (%s)",
			ch.Username, ch.DeviceHostname, ch.OldTag, ch.NewTag, ch.Reason)
		reasonKey := "stale-tag"
		if ch.Reason == "via-disabled-but-canonical" {
			reasonKey = "update-via"
		}
		if strings.HasPrefix(ch.Reason, "stale-pref-") {
			// B356: keep the throttle bucket per REASON. "the relay died and we
			// moved the device" and "the tag form changed" are different events and
			// must not silence each other.
			reasonKey = ch.Reason
		}
		if shouldAlert(ch.DeviceHostname, reasonKey, time.Now()) {
			sendPreferredExitAlert(n, PreferredExitAlertInput{
				Action: PrefActionUpdate, Hostname: ch.DeviceHostname, Username: ch.Username,
				OldTag: ch.OldTag, NewTag: ch.NewTag, Reason: ch.Reason,
				UserID: ch.UserID, ViaEnabled: ch.ViaEnabled,
			})
		}
		s.reapplyACLAfterPrefWrite("update", ch)
	case "clear":
		// B279 (v1.5.46): the stored preference is a CLASS tag
		// ("tag:exit-node" / "tag:public" / ...), which names a role,
		// not a node. Drop the row: "any exit-node" is the state you
		// get by having no preference, and keeping the value armed the
		// phantom-hostname bug (TagToHostname → "node").
		if err := db.DeleteDeviceExitNodePref(s.dbc(), ch.UserID, ch.DeviceHostname); err != nil {
			log.Printf("preferred-reconciler: CLEAR %s/%s (%s) FAILED: %v",
				ch.Username, ch.DeviceHostname, ch.OldTag, err)
			return
		}
		_ = db.AppendAuditLogWithTarget(s.dbc(), 0, "system",
			"preferred_exit_reconciled",
			fmt.Sprintf("CLEAR pref hostname=%s user=%s was=%s reason=%s",
				ch.DeviceHostname, ch.Username, ch.OldTag, ch.Reason),
			"headscale_node", ch.DeviceHostname)
		log.Printf("preferred-reconciler: CLEAR %s/%s — dropped the class-tag preference %s (%s)",
			ch.Username, ch.DeviceHostname, ch.OldTag, ch.Reason)
		if shouldAlert(ch.DeviceHostname, "clear", time.Now()) {
			sendPreferredExitAlert(n, PreferredExitAlertInput{
				Action: PrefActionClear, Hostname: ch.DeviceHostname, Username: ch.Username,
				OldTag: ch.OldTag, Reason: ch.Reason, UserID: ch.UserID,
			})
		}
		s.reapplyACLAfterPrefWrite("clear", ch)
	}
}

// viaIntOf renders the strict-pin flag the way the audit row and the Telegram alert
// have always carried it (`via=1` / `via=0`), so an operator grepping the journal for
// the old shape keeps working after B399 made the flag a carried value instead of a
// literal.
func viaIntOf(v bool) int {
	if v {
		return 1
	}
	return 0
}

// reapplyACLAfterPrefWrite is the B361 propagation trigger for a preference the
// RECONCILER changed.
//
// Measured on the reference deployment the day this block was written: after the
// assignment returned (B360), the four artefacts that depend on it converged at
// four unrelated moments over ~65 minutes — ownership 15:03, the stored
// preferences 15:43 (the hourly reconciler), the relay's routes had needed a
// manual sync since 12:44, and the ACL only at 16:07. A preference write is a
// decision the ACL must follow, and the ACL is what pins the device, so the write
// now triggers the same throttled drift check every other path uses.
//
// It goes through `ReapplyACLAfterPreferenceChange` (pref_reapply_b361.go), i.e.
// the callback main.go wires to THIS service's own `applyACLIfDrifted` — one
// implementation, one 60s budget shared with the ownership flips, so a burst of
// preference changes becomes ONE apply and a deferral always leaves a log line
// naming the budget. A nil hook is a no-op, never a panic: the preference write
// must not fail because the trigger is absent (a test, or a boot path that did not
// wire it).
func (s *Service) reapplyACLAfterPrefWrite(action string, ch *ReconcilerChange) {
	ReapplyACLAfterPreferenceChange("skygate-preferred-reconciler",
		fmt.Sprintf("%s preference for %s/%s (tag=%s, reason=%s) — the per-device autogroup:internet pin must follow the stored value",
			action, ch.Username, ch.DeviceHostname, ch.NewTag, ch.Reason))
}

// reportStalePref is the B356 surface for a device whose stored preference could
// not be acted on: one audit row + one rate-limited notification per (device,
// reason) per hour, and never a silent skip.
//
// Why an audit row at all, when B341's skips are log-only: a B356 reason describes a
// device that is CURRENTLY unable to reach the internet through its pinned relay —
// the operator's "their internet access broke and nothing said so". That belongs in
// the same durable trail as the repairs (`preferred_exit_reconciled`), with the
// device, the stored value, the reason and the state the monitor reported, so
// /admin/audit?action=preferred_exit_reconciled answers both halves of the story:
// what the engine changed and what it refused to change.
//
// The throttle is the SAME shouldAlert window the alerter uses, consulted once, so a
// state that persists for days writes one row per hour instead of one per tick.
func (s *Service) reportStalePref(ch *ReconcilerChange, live bool, n ReconcilerNotifier) {
	mode := "would report"
	if live {
		mode = "reported"
	}
	if !shouldAlert(ch.DeviceHostname, ch.Reason, time.Now()) {
		return
	}
	detail := fmt.Sprintf("STALE-PREF hostname=%s user=%s stored=%s reason=%s relay_state=%s candidate=%s rules=%d set_by_user_id=%d",
		ch.DeviceHostname, ch.Username, ch.OldTag, ch.Reason, ch.RelayState, ch.NewTag, ch.RuleCount, ch.SetByUserID)
	if live {
		_ = db.AppendAuditLogWithTarget(s.dbc(), 0, "system",
			"preferred_exit_reconciled", detail, "headscale_node", ch.DeviceHostname)
	}
	log.Printf("preferred-reconciler: %s (%s) %s", mode, ch.Reason, detail)
	// B465: the message kind follows the REASON. A row we could not trust says "not
	// measured", never "your pin is stale" — the two send the operator to different
	// places (the relay vs the monitor).
	action := PrefActionStale
	if ch.Reason == "stale-pref-relay-unmeasured" {
		action = PrefActionUnmeasured
	}
	measuredAgo, measuredAt := "", ""
	if !ch.RelayCheckedAt.IsZero() {
		measuredAgo = humanDuration(time.Since(ch.RelayCheckedAt))
		// B429: a timestamp an operator reads goes through the ONE localizer — the
		// machine's zone is not the operator's (the release that shipped at 08:00 MSK was
		// announced as 05:00 UTC).
		measuredAt = localtime.FormatSeconds(ch.RelayCheckedAt)
	}
	sendPreferredExitAlert(n, PreferredExitAlertInput{
		Action: action, Hostname: ch.DeviceHostname, Username: ch.Username,
		OldTag: ch.OldTag, NewTag: ch.NewTag, Reason: ch.Reason,
		RelayState: ch.RelayState, RelayMeasuredAgo: measuredAgo, RelayMeasuredAt: measuredAt,
		Rules:  int64(ch.RuleCount),
		UserID: ch.UserID, SetByUserID: ch.SetByUserID,
	})
}

// humanDuration renders an age the way an operator reads it in a chat message: minutes
// under two hours, hours under two days, days beyond that.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < 90*time.Second:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < 90*time.Minute:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

// DistinctExitNodesOrZero returns DistinctExitNodes
// (0 if not set) — used by the log message in
// applyReconcilerChange for "skip" actions.
//
// 2026-09-03: v1.5.2 (B229).
func (c *ReconcilerChange) DistinctExitNodesOrZero() int {
	// We don't store the distinct count on the
	// ReconcilerChange struct (it only matters for
	// the log line on skip actions). The
	// DevicePrefState.DistinctExitNodes is the
	// authoritative source; the log is best-effort
	// and uses the value embedded in Reason
	// description if we ever add it. For now,
	// returning 0 is fine because the log line
	// prints the dominant exit_node hostname (which
	// is enough for the operator to know which exit
	// would have been picked).
	return 0
}
