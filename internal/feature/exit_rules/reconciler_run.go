package exit_rules

import (
	"context"
	"fmt"
	"log"
	"strings"

	"skygate/internal/db"
)

// ReconcileDeviceExitNodePrefs walks the (user, device)
// pairs and applies the changes described in the file
// header. Returns the list of changes (for logging +
// alerter). Live-mode controlled by
// SKYGATE_PREFERRED_RECONCILER_LIVE.
//
// On any DB error the function returns early with the
// error; the caller logs + retries on the next tick.
// Partial changes already applied in the same call are
// NOT rolled back (the audit_log rows are the recovery
// surface).
//
// 2026-09-03: v1.5.2 (B229).
//
// B356 (2026-10-07) — THE SUBJECT SET IS THE UNION, and that is the L-54 rule.
//
// The list of devices to judge used to be "every (user, device) with an ENABLED
// device_rules row". A preference is a row in `device_exit_node_prefs`, and the row
// that breaks a device is exactly the one whose rules have gone away (or never
// existed): `a71` — the operator's own report — plus a device whose rules were
// deleted is pinned for ALL of its internet traffic by the B265 per-device
// `autogroup:internet` grant, and a device with no rules was not a candidate at
// all. A decision whose subject set is built from a DIFFERENT table than the one it
// writes cannot see the rows it must repair (L-54: "look for the filter that
// defines the SUBJECT SET of a decision").
//
// So the pass now walks rule pairs ∪ preference rows. For a pair that has both, the
// second loop skips it (the planner already ran with the richer state).
func (s *Service) ReconcileDeviceExitNodePrefs(ctx context.Context, n ReconcilerNotifier) ([]ReconcilerChange, error) {
	if n == nil {
		n = noopNotifier{}
	}
	live := PreferredExitReconcilerLive()

	// B356: one health read for the whole pass. Every relay's last verdict is what
	// answers "can the relay this preference names carry traffic at all?".
	health := loadRelayHealth(s.dbc())
	// B361: and one read of the assignment table, so the pass can answer the OTHER
	// half — "does that relay serve anything this device can use?" — for a device
	// whose rule set is empty and which therefore has no per-device owner to
	// compare against. Keyed by TAG (the same shape the ACL pin uses, so the
	// planner, the page and the generated policy can never disagree about which
	// relay a preference names).
	ownerTagsByPrefix, ownershipKnown := loadOwnerTagByPrefix(s.dbc())

	// Step 1: every (user, device) pair that has
	// `device_rules` rows. We need the (user_id,
	// device_hostname) tuple to look up both the
	// existing pref AND the dominant exit_node.
	type userDevice struct {
		userID   int64
		hostname string
	}
	rows, err := s.dbc().QueryContext(ctx, `
		SELECT DISTINCT user_id, device_hostname
		  FROM device_rules
		 WHERE enabled = 1
		   AND device_hostname <> ''
		   AND user_id IS NOT NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("reconciler: list rule pairs: %w", err)
	}
	var pairs []userDevice
	seenPair := make(map[string]bool)
	for rows.Next() {
		var p userDevice
		if err := rows.Scan(&p.userID, &p.hostname); err != nil {
			rows.Close()
			return nil, err
		}
		if p.userID == 0 || p.hostname == "" {
			continue
		}
		pairs = append(pairs, p)
		seenPair[pairKey(p.userID, p.hostname)] = true
	}
	rows.Close()

	// Step 1b (B356): and every device that already HAS a preference, whether or
	// not a rule still names it. This is the population the live incident lived in.
	if prefRows, perr := db.ListAllDeviceExitNodePrefs(s.dbc()); perr != nil {
		log.Printf("preferred-reconciler: list preference rows: %v — the stale-preference pass skips this tick", perr)
	} else {
		for _, p := range prefRows {
			if p.UserID == 0 || p.DeviceHostname == "" || p.ExitNodeTag == "" {
				continue
			}
			key := pairKey(p.UserID, p.DeviceHostname)
			if seenPair[key] {
				continue
			}
			seenPair[key] = true
			pairs = append(pairs, userDevice{userID: p.UserID, hostname: p.DeviceHostname})
		}
	}

	var changes []ReconcilerChange
	usernameCache := make(map[int64]string)

	for _, p := range pairs {
		// Resolve username once per user.
		username := usernameCache[p.userID]
		if username == "" {
			_ = s.dbc().QueryRowContext(ctx,
				`SELECT username FROM portal_users WHERE id = $1`,
				p.userID,
			).Scan(&username)
			usernameCache[p.userID] = username
		}

		state, err := s.collectDevicePrefState(ctx, p.userID, username, p.hostname, health, ownerTagsByPrefix, ownershipKnown)
		if err != nil {
			log.Printf("preferred-reconciler: state for %s/%s: %v", username, p.hostname, err)
			continue
		}

		ch, ok := PlanDevicePrefChange(state)
		if !ok {
			continue
		}
		changes = append(changes, *ch)

		// Apply or dry-run.
		s.applyReconcilerChange(ctx, ch, live, n)
	}

	// Per-user prefs (device_hostname='') are not in
	// scope — they're managed by /my/exit-nodes, not
	// B229. Log a one-line count for visibility.
	perUserRows, err := s.dbc().QueryContext(ctx, `
		SELECT COUNT(*) FROM device_exit_node_prefs
		 WHERE device_hostname = '' OR device_hostname IS NULL
	`)
	if err == nil {
		var n_skipped int
		_ = perUserRows.Scan(&n_skipped)
		perUserRows.Close()
		if n_skipped > 0 {
			log.Printf("preferred-reconciler: %d per-user prefs (device_hostname='') skipped — managed by /my/exit-nodes, not B229", n_skipped)
		}
	}

	return changes, nil
}

// collectDevicePrefState populates the in-memory shape
// the pure PlanDevicePrefChange function consumes. The
// DB calls live here; the decision logic lives in
// PlanDevicePrefChange (testable without a DB).
//
// 2026-09-03: v1.5.2 (B229).
//
// B-pending-write (v1.5.42, 2026-09-21): the previous WHERE
// `user_id = $1 AND device_hostname = $2` filter only matched
// the denormalised `device_hostname` column. Between the moment
// headscale saw the new hostname and the moment B231 syncs the
// denormalised column (via reconciler_rename.go), B229 would
// look for rules under the new hostname and find NONE — the
// rules still carried the OLD hostname. The reconciler would
// then decide "0 rules for this device" → "no dominant →
// create pref" or "do nothing" depending on the path, and the
// user's preferred exit-node would not match the device's
// actual exit-node. Fix: match EITHER the denormalised hostname
// OR the current hostname via node_owner_map. Either branch
// alone covers the pre-rename or post-rename case; both together
// are idempotent (the OR is symmetric). The sub-select on
// node_owner_map is parameterised on (hostname, user_id) so it
// uses the same indexes as the existing reconciler lookups.
//
// B356 (2026-10-07): `health` is the last verdict per relay (keyed by lowercased
// hostname). A nil / incomplete map is safe and means "never measured", which the
// planner treats as "leave the row alone" — absence of evidence must not rewrite
// an operator's data. The parameter lives on this function rather than on a
// wrapper so a contract that reads the function body still reads the SQL
// (scripts/check_apply_acl_drifted_and_rename.sh contract C1 anchors on this
// name, and a two-line wrapper in front of the real body would have made that
// extraction a false FAIL).
func (s *Service) collectDevicePrefState(ctx context.Context, userID int64, username, hostname string, health map[string]relayHealth, ownerTagsByPrefix map[string]string, ownershipKnown bool) (DevicePrefState, error) {
	state := DevicePrefState{
		UserID:         userID,
		Username:       username,
		DeviceHostname: hostname,
	}
	// Existing pref.
	existing, _ := db.GetDeviceExitNodePref(s.dbc(), userID, hostname)
	state.ExistingPrefTag = existing.ExitNodeTag
	state.ExistingPrefVia = existing.ViaEnabled
	// B399: a row the operator removed BY HAND (kept, empty, flagged) is a decision,
	// not an absence — `PlanDevicePrefChange` refuses to re-create it.
	state.ExistingPrefOptedOut = existing.OptedOut
	// B356: the provenance of that row, and whether the relay it names can serve
	// anything right now. `set_by_user_id = 0` is "the engine derived this";
	// anything else is a human decision the engine must not rewrite.
	state.ExistingPrefSetByUserID = existing.SetByUserID
	state.PrefRelayOwnershipKnown = ownershipKnown
	if existing.ExitNodeTag != "" {
		if host := strings.ToLower(strings.TrimSpace(TagToHostname(existing.ExitNodeTag))); host != "" {
			state.PrefRelayHostname = host
			if h, ok := health[host]; ok {
				state.PrefRelayKnown = true
				state.PrefRelayUsable = h.Usable
				state.PrefRelayState = h.State
				state.PrefRelayFresh = h.Fresh
				state.PrefRelayChecked = h.CheckedAt
			}
			// B361: and how many prefixes that relay serves to ANYBODY. Zero is the
			// a71 case (the relay owns none of the 120 rows in the assignment table)
			// and is what makes "the device has no rules and its egress depends
			// entirely on this relay" actionable instead of a bare skip.
			for _, tag := range ownerTagsByPrefix {
				if strings.EqualFold(strings.TrimSpace(tag), strings.TrimSpace(existing.ExitNodeTag)) {
					state.PrefRelayPrefixCount++
				}
			}
			state.PrefRelayOwnsPrefix = state.PrefRelayPrefixCount > 0
		}
	}
	// Dominant exit_node + distinct count + total.
	//
	// Two-branch OR: pre-rename (denormalised hostname still old)
	// OR post-rename (node_owner_map reflects the new hostname).
	// Either branch alone covers the pre-rename or post-rename
	// case; both together are idempotent (the OR is symmetric).
	//
	// B319 (2026-09-24) — WHY THE SUB-SELECT LOOKS LIKE THIS. It used to read
	//
	//	OR device_id IN (SELECT node_id FROM node_owner_map
	//	                  WHERE user_id = $1 AND hostname = $2)
	//
	// and on PostgreSQL that query could never run: `device_rules.device_id` is
	// INTEGER while `node_owner_map.node_id` is TEXT, so the planner answered
	// `ERROR: operator does not exist: integer = text (SQLSTATE 42883)` and every
	// pass logged
	//
	//	preferred-reconciler: state for <user>/<device>: rules for …: ERROR: …
	//
	// — which is exactly what the operator saw on the agent VM ("правила перестали
	// работать"): the preferred-exit reconciler could not compute the state for ANY
	// device that has an ownership row, so those devices were skipped on every tick.
	// SQLite hides this class completely (dynamic typing compares 9 with '9' happily),
	// which is why it survived the whole test suite.
	//
	// The second defect was hidden INSIDE the first: `node_owner_map` has no
	// `user_id` column (it links a node through `headscale_user_id`, `username` and
	// `tag` — see internal/db/device_owner_b316.go), so that predicate was silently
	// resolved against the OUTER `device_rules.user_id`, i.e. it filtered nothing and
	// correlated nothing. `node_id` is unique per node and the outer query already
	// scopes the user, so the sub-select needs only the hostname; re-adding the owner
	// here would be wrong anyway, because headscale rewrites a TAGGED node's user to
	// `tagged-devices` (B316) and portal ids are not headscale ids.
	//
	// `CAST(device_id AS TEXT)` is valid on both backends and was verified against the
	// live PostgreSQL database (the same 45 rules are returned).
	ruleRows, err := s.dbc().QueryContext(ctx, `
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
		return state, fmt.Errorf("rules for %s/%s: %w", username, hostname, err)
	}
	defer ruleRows.Close()
	var totalRules int
	var dominant string
	for ruleRows.Next() {
		var h string
		var c int
		if err := ruleRows.Scan(&h, &c); err != nil {
			continue
		}
		totalRules += c
		if h == "" {
			// B341.1 (2026-10-02, live) — AN EMPTY exit_node_id IS NOT A RELAY.
			//
			// The query groups by exit_node_id, and a device whose rules name no
			// relay produces exactly one group: `('', 11)`. Counting it as a
			// distinct relay made `DistinctExitNodes == 1` for the one shape B341
			// exists for, so the derive-from-prefix_owner branch below
			// (`totalRules > 0 && DistinctExitNodes == 0`) was UNREACHABLE in
			// production while its unit test — which hand-built the state with
			// `DistinctExitNodes: 0` — passed. Measured on the reference VM after
			// the B341 build went live: `cyborg` (11 rules, every one with an empty
			// relay, no preference) logged
			//
			//	preferred-reconciler: SKIP skyadmin/cyborg —
			//	reason=missing-pref-relay-untagged rules=11 distinct_relays=0
			//
			// i.e. the named skip B341 added to make the state visible was
			// reporting a relay it did not have. Skipping the empty group makes
			// the count mean what every reader (and the B341 planner) assumes it
			// means; a device with real relays is unaffected, because its groups
			// are unchanged and only the empty one is dropped.
			continue
		}
		if dominant == "" {
			// The query orders by COUNT(*) DESC, so the first non-empty group is
			// still the dominant relay — the empty group can no longer shadow it.
			dominant = h
		}
		state.DistinctExitNodes++
	}
	state.TotalRules = totalRules
	state.DominantExitHostname = dominant
	// Canonical tag for the dominant exit_node.
	if dominant != "" {
		state.CanonicalTag, _ = db.NormalizeExitNodeTag(s.dbc(), dominant)
	}
	// B341 (2026-10-01) / B345 (2026-10-03): ask the assignment table which relay
	// the DATA plane would use for the prefixes these rules cover.
	//
	// B341 ran this ONLY when the rules named no relay. B345 removed that guard: a
	// rule that names a relay can name one that does NOT own the prefixes it
	// covers, and then the destination half (the per-CIDR ACL pin, from
	// `prefix_owner`) and the device half (this preference) disagree — the device's
	// exit node cannot serve the routes its own grants allow, and the site does not
	// open however many rules the operator adds. Measured live on cyborg
	// 2026-10-03: `youtube.com → karolina` while emilia owned all ten youtube
	// prefixes (and was the only node advertising them).
	//
	// The cost is one extra query per device per tick (the sweep runs hourly), and
	// the planner ignores the result unless exactly one relay owns the covered
	// prefixes AND it carries a per-node tag — otherwise the previous behaviour is
	// unchanged.
	if totalRules > 0 {
		owners, err := db.OwnerTagCountsForDeviceRules(s.dbc(), userID, hostname)
		if err != nil {
			// Not fatal: the caller logs and skips this device, exactly as it does
			// for a failed rule aggregation.
			return state, fmt.Errorf("owner tags for %s/%s: %w", username, hostname, err)
		}
		state.OwnerDistinct = len(owners)
		if state.OwnerDistinct == 1 {
			for owner := range owners {
				state.OwnerCanonicalTag, _ = db.NormalizeExitNodeTag(s.dbc(), owner)
			}
		}
	}
	// Also resolve canonical tag for the device's
	// own hostname (used in the existing-pref branch
	// to detect tag mismatch). This is the same
	// query NormalizeExitNodeTag does, but with the
	// device's hostname (not the exit's). The
	// caller decides which to use; PlanDevicePrefChange
	// uses the same logic.
	return state, nil
}
