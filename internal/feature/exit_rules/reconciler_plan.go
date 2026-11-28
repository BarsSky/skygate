package exit_rules

// reconciler.go — v1.5.2 (B229) — preferred-exit auto-reconcile.
//
// What this does
// ---------------
// The B77 tag-autoupdater pins per-CIDR grant'ы in the
// headscale ACL only when a row exists in
// `device_exit_node_prefs` for the device. Pre-B229, those
// rows were created ONLY via the manual UI flow:
//
//   - POST /my/devices/preferred-exit (self-service)
//   - POST /admin/devices/preferred-exit (admin override)
//
// If a user added a `device_rules` row via /my/exit-rules
// (e.g. "cyborg → emilia → 8.8.8.0/24") but never visited
// /my/devices to pin emilia as preferred, the per-CIDR
// grant landed in headscale WITHOUT the `via: tag:dev-
// infra-emilia` clause. Tailscale then routed the
// traffic through the default exit (DERP / direct),
// not through emilia. The user's "cyborg → emilia" rule
// was effectively decorative (it was ALLOWED, not
// PINNED).
//
// This reconciler runs in the background (boot + every
// 1h) and:
//
//   1. For every (user, device) pair that has enabled
//      `device_rules` rows, find the dominant
//      `exit_node_id` (most common across the device's
//      rules). If it's unanimous — i.e. ALL rules
//      point at the same exit_node — auto-create a
//      `device_exit_node_prefs` row (via_enabled=true)
//      so the next ACL build attaches the `via:` clause.
//
//   2. For every existing `device_exit_node_prefs` row,
//      verify the stored `exit_node_tag` still matches
//      the canonical `tag` in `node_owner_map` for the
//      hostname. This catches two stale-tag classes:
//        a. Legacy `tag:exit-<host>` rows that pre-date
//           the v0.33.1.39 / B118 cutover to
//           `tag:dev-infra-<host>` and somehow survived
//           the V061 migration (e.g. the hostname was
//           missing from node_owner_map at migration
//           time, so the JOIN didn't match).
//        b. Rows whose hostname was renamed in headscale
//           but the prefs row kept the old tag.
//
//      When the canonical tag differs from the stored
//      tag, UPDATE the prefs row + re-enable via_enabled
//      (the V061 backfill intentionally skipped re-enable
//      for unresolved rows; B229 is the catch-up).
//
// Safety
// ------
// Every change is recorded in `audit_log` with
// action=`preferred_exit_reconciled`,
// target_type=`headscale_node`, target_id=hostname. The
// operator can `/admin/audit?action=preferred_exit_reconciled`
// to see every change in chronological order and
// reverse via SQL if needed (DELETE FROM
// device_exit_node_prefs WHERE ...).
//
// A rate-limited Telegram alert (1 per (hostname, reason)
// per 1h) is sent so the operator sees the FIRST change
// per device per session without spam on bulk reconciles.
//
// The reconciler is **read-only** when the
// `SKYGATE_PREFERRED_RECONCILER_LIVE` env var is unset
// (the default). The boot-time + tick runs log every
// change it WOULD make without writing. Setting the env
// var to "true" / "1" / "yes" enables the writes. This
// matches the B188 (v0.61 migration) safety belt: surface
// the impact, let the operator flip the switch.
//
// 2026-09-03: v1.5.2 (B229).

import (
	"strings"
	"time"

	"skygate/internal/db"
)

// ReconcilerChange — single change the reconciler applied
// (or would apply in dry-run mode). Returned from
// ReconcileDeviceExitNodePrefs so the caller (the
// background goroutine in handlers.go) can render a
// "B229 made N changes this tick" log line and pass the
// list to the optional Telegram alerter.
//
// 2026-09-03: v1.5.2 (B229).
type ReconcilerChange struct {
	Action         string // "create" | "update" | "skip"
	UserID         int64
	Username       string // for the audit row + Telegram
	DeviceHostname string
	OldTag         string // "" for create
	NewTag         string
	RuleCount      int    // how many device_rules pointed at NewTag
	Reason         string // "missing-pref-unanimous" | "missing-pref-split" | "stale-tag" | "via-disabled-but-canonical"
	// B341 (2026-10-01) adds: "missing-pref-owner-derived" (created from
	// prefix_owner — the same table the ACL pin uses), and the visible skips
	// "missing-pref-no-relay" (no relay on the rules AND no owner for their
	// prefixes), "missing-pref-owner-split" (the device's prefixes are served by
	// different relays) and "missing-pref-owner-untagged" / "missing-pref-relay-untagged"
	// (the relay exists but carries no per-node tag yet).
	//
	// B356 (2026-10-07) adds the stale-EXISTING-preference family, mirroring the
	// B341 vocabulary so the two halves of one decision read the same way:
	// "stale-pref-relay-unusable" (a derived preference re-pointed because its
	// relay is not usable — the move), "stale-pref-no-owner" /
	// "stale-pref-owner-split" / "stale-pref-owner-untagged" /
	// "stale-pref-owner-is-pref-relay" (cannot decide — visible skips), and
	// "stale-pref-human-pinned" / "stale-pref-human-non-owner" (a HUMAN's choice
	// that the engine refuses to rewrite and instead surfaces).
	//
	// B399 (2026-10-19) adds "operator-opted-out": the operator removed this
	// device's preference (or its strict pin) BY HAND, and the engine must not
	// re-create it — the exact loop the operator reported («отключаю strict mode …
	// он ставиться обратно»). It is a SKIP, logged and audited, never a write.
	SetByUserID int64  // B356: provenance of the existing row (0 = derived by the engine)
	RelayState  string // B356: the B273 state of the relay the existing preference names
	// B465: when that state was measured. Carried so the operator-facing message and the
	// audit row can say HOW OLD the verdict is — a `skip` that quotes an expired
	// measurement as a current fact sent the operator hunting a healthy relay.
	RelayCheckedAt time.Time
	// ViaEnabled is the strict-pin flag this change WRITES. Create defaults to true
	// (the pre-B399 behaviour for a derived row); an UPDATE carries the existing
	// row's flag forward (B399): re-pointing a device must not silently re-enable a
	// pin somebody switched off — that was the second half of the same report.
	ViaEnabled bool
	// OptedOut is set on the "operator-opted-out" skip so the caller can say WHY
	// nothing happened without re-reading the row.
	OptedOut bool
}

// DevicePrefState is the in-memory shape of one
// (user, device) pair's input to the decision function.
// The DB-touching ReconcileDeviceExitNodePrefs populates
// a list of these and calls PlanDevicePrefChange per
// item; PlanDevicePrefChange is the unit-tested pure
// function that picks what (if anything) to do.
//
// 2026-09-03: v1.5.2 (B229).
type DevicePrefState struct {
	UserID               int64
	Username             string
	DeviceHostname       string
	ExistingPrefTag      string // "" if no row
	ExistingPrefVia      bool   // via_enabled of the existing row
	DistinctExitNodes    int    // 0, 1, 2+ — count of distinct exit_node_id across the device's rules
	DominantExitHostname string // hostname of the most-common exit_node_id
	TotalRules           int
	CanonicalTag         string // resolved from node_owner_map via NormalizeExitNodeTag ("" if not resolvable)

	// B341 (2026-10-01) — the device's rules name NO relay at all.
	//
	// Live case: device `cyborg` had 11 youtube rules with exit_node_id='' and no
	// device_exit_node_prefs row, so the rule "existed" but the device had no exit
	// node and nothing happened — while `skyworker`, whose rules do name a relay,
	// worked. Since B275 the ACL pins those prefixes from prefix_owner(), i.e. the
	// DATA plane has already decided which relay serves them; the DEVICE half of
	// that one decision was never made and nothing said so.
	//
	// OwnerDistinct is how many distinct relays own the prefixes this device's
	// enabled subnet/ip rules cover (0 = none of its prefixes has an owner).
	// OwnerCanonicalTag is the resolved per-node tag when exactly one relay owns
	// them ("" when that relay has no tag yet, or when they are split).
	OwnerDistinct     int
	OwnerCanonicalTag string

	// B356 (2026-10-07) — the half B341/B345 left out: an EXISTING preference
	// whose relay cannot serve anything.
	//
	// B341 derived a preference when none existed; B345 repaired one that named a
	// non-owner. Neither asked "is the relay this ROW names still able to carry
	// traffic?" — and nothing re-evaluated an existing row on a periodic pass, so a
	// derived preference kept pointing at a relay that had gone offline while the
	// data plane (`prefix_owner`) had already moved every prefix to somebody else.
	//
	// Live on the reference deployment (2026-10-07): relays `karolina` and
	// `sharlotta` went offline; `prefix_owner` had 139/139 rows on `emilia` while
	// `basic` and `skyworker` were still pinned to `tag:dev-infra-karolina`. Since
	// B265 the per-device `autogroup:internet` grant carries
	// `via=[<preferred tag>]`, which headscale applies as a permission FILTER — so
	// those two devices lost their routes and nothing re-pointed them.
	//
	// ExistingPrefSetByUserID is the provenance every surface must respect:
	// 0 = the engine derived this row (safe to re-point), != 0 = a human chose it
	// (surface it, never rewrite it).
	ExistingPrefSetByUserID int64

	// PrefRelayKnown/PrefRelayUsable describe the relay the EXISTING preference
	// names, using the B273 predicate (`online` | `untagged` are usable). Known is
	// false when `exit_node_health` has no row for that relay — "we have never
	// measured it" is NOT "it is broken", so the planner leaves such a row alone.
	// The zero value of both fields therefore means "unknown" and preserves the
	// pre-B356 decision for every caller that does not populate them.
	PrefRelayKnown  bool
	PrefRelayUsable bool
	// PrefRelayState is the raw B273 state string (`online`/`untagged`/`degraded`/
	// `offline`), carried so the log line and the audit row can name what the
	// monitor actually said instead of only "not usable".
	PrefRelayState string
	// B465 — WHEN was that state measured, and is it recent enough to decide anything?
	//
	// measured on the operator's installation (2026-11-12): a payload announced
	// «пин на exit-узел устарел … состояние узла: offline» for a relay that was
	// ONLINE at that moment and had never left `online` that day. The row behind it
	// came from a restored copy whose relays never connect to it, so the verdict was
	// hours old — and the message presented it as a fact about the operator's device.
	// PrefRelayFresh is that separate question; the zero value (false) means "not
	// known to be fresh" and makes the planner REPORT the age instead of acting.
	PrefRelayFresh   bool
	PrefRelayChecked time.Time

	// B361 (2026-10-07) — THE DEVICE THAT HAS NO RULES AT ALL.
	//
	// The a71 case verbatim: ZERO rows in `device_rules`, one
	// `device_exit_node_prefs` row set by a HUMAN ~46 days earlier, and
	// `prefix_owner` holding 120 rows — every one of them another relay
	// (karolina) while the preference named emilia, which advertised only
	// `0.0.0.0/0` + `::/0`. Since B265 that preference is emitted as
	// `via=[the preferred tag]` on the per-device `autogroup:internet` grant and
	// headscale applies `via` as a permission FILTER, so the device's egress was
	// restricted to a relay that served none of its destinations.
	//
	// B356's safety net never fired (the relay was `online`) and this reconciler
	// skipped the device with `stale-pref-no-owner`, because `OwnerDistinct` is
	// built from the device's RULES — of which there are none. The facts the
	// operator needs are therefore carried here explicitly: which relay the
	// preference names, and how many prefixes that relay serves to anybody at all.
	// Zero is the a71 case.
	PrefRelayHostname    string
	PrefRelayOwnsPrefix  bool
	PrefRelayPrefixCount int
	// PrefRelayOwnershipKnown is "the assignment table was readable AND not
	// empty". An empty `prefix_owner` (a fresh install, or a pass before the first
	// assignment) answers NOTHING, and "I cannot answer" must keep the pre-B361
	// decision — the same rule the B273 health predicate applies to a relay the
	// monitor has never measured. Without this, the first reconcile on a fresh
	// install would report every pinned device as owning nothing.
	PrefRelayOwnershipKnown bool

	// B399 (2026-10-19) — THE OPERATOR SAID NO, AND THAT MUST SURVIVE THE NEXT TICK.
	//
	// Measured live, verbatim: «несмотря на то что для skyworker я отключаю strict
	// mode по karolina он ставиться обратно». The audit log over six hours:
	//
	//	19:08:56  skyadmin  my_device_preferred_exit_set  hostname=skyworker tag=
	//	18:17:12  system    preferred_exit_reconciled     CREATE … via=1 reason=missing-pref-unanimous
	//	17:30:39  skyadmin  my_device_preferred_exit_set  hostname=skyworker tag=
	//	13:17:12  system    preferred_exit_reconciled     CREATE … via=1 reason=missing-pref-unanimous
	//
	// Clearing a preference DELETED the row, so the next pass saw "a device with
	// rules and no preference" and created one — with `via_enabled = 1`, i.e. it
	// restored the exact filter the operator had just removed. ExistingPrefOptedOut
	// is that decision made visible (V080): the row is kept, empty, and flagged, and
	// no automatic change may touch it.
	ExistingPrefOptedOut bool
}

// PlanDevicePrefChange is the pure decision function —
// given a DevicePrefState, return the change to apply
// (or nil for no-op / skip). Extracted from the
// DB-touching function so the unit tests don't need an
// in-memory sqlite (no modernc.org/sqlite / sqlmock in
// go.mod). The DB layer simply calls this once per
// (user, device) and applies the result.
//
// Returns:
//   - change, true  → apply this change (write if live,
//     log-only if dry-run)
//   - nil, false     → no-op (everything already correct)
//
// 2026-09-03: v1.5.2 (B229).
func PlanDevicePrefChange(s DevicePrefState) (*ReconcilerChange, bool) {
	// B399 (2026-10-19) — THE OPERATOR'S "NO" COMES FIRST.
	//
	// A row that exists with `opted_out = 1` is not "missing": it is the record of a
	// human removing this device's preference (or its strict pin). Before B399 the
	// clear path DELETED the row and this function could not tell the two apart, so
	// the create branches below re-created the preference on the next tick with
	// `via_enabled = 1`. Measured live, twice in six hours:
	//
	//	19:08:56  skyadmin  my_device_preferred_exit_set  hostname=skyworker tag=
	//	18:17:12  system    preferred_exit_reconciled     CREATE … via=1 reason=missing-pref-unanimous
	//
	// Reporting it as a skip (not a silent no-op) is deliberate: the operator can see
	// that the engine wanted to act and did not.
	if s.ExistingPrefOptedOut {
		return &ReconcilerChange{
			Action:         "skip",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			RuleCount:      s.TotalRules,
			NewTag:         s.CanonicalTag,
			Reason:         "operator-opted-out",
			OptedOut:       true,
		}, true
	}
	// Case 1: no existing pref. We need a unanimous
	// exit_node to auto-derive; otherwise the
	// operator's intent is split (some rules at
	// emilia, some at karolina) and we shouldn't pick
	// one for them.
	if s.ExistingPrefTag == "" {
		// B341 (2026-10-01) — the device's rules name NO relay.
		//
		// This case used to be invisible twice over: ReconcileDeviceExitNodePrefs
		// filtered such devices out of the pair list entirely (`AND exit_node_id
		// <> ''`), and if one reached here it fell into the silent
		// `CanonicalTag == ""` branch below. Live: `cyborg` had 11 youtube rules
		// with an empty relay and no preference — the rule existed, the ACL pinned
		// the prefixes (from prefix_owner, B275), and the device still had no exit
		// node, so nothing happened on the client.
		//
		// The honest source for "which relay would the data plane use?" is the
		// SAME table the pin comes from. Deriving from it is not a guess: it is the
		// decision B275 already made. Everything below is still create-only and
		// still skips (visibly) when the answer is not unique.
		if s.TotalRules > 0 && s.DistinctExitNodes == 0 {
			skip := func(reason string, newTag string) (*ReconcilerChange, bool) {
				return &ReconcilerChange{
					Action:         "skip",
					UserID:         s.UserID,
					Username:       s.Username,
					DeviceHostname: s.DeviceHostname,
					RuleCount:      s.TotalRules,
					NewTag:         newTag,
					Reason:         reason,
				}, true
			}
			switch {
			case s.OwnerDistinct == 0:
				// No relay on the rule AND no owner for its prefixes: nothing to
				// derive from. Reported instead of silently ignored — this is the
				// shape the operator cannot see today.
				return skip("missing-pref-no-relay", "")
			case s.OwnerDistinct > 1:
				// The device's prefixes are served by different relays, so there is
				// no single exit node to pin it to. The operator picks.
				return skip("missing-pref-owner-split", s.DominantExitHostname)
			case s.OwnerCanonicalTag == "":
				// One owner, but its node carries no per-node tag yet (the B77
				// autoupdater has not run, or the relay was just added). Deriving a
				// tag from a class tag here is exactly the B279 defect.
				return skip("missing-pref-owner-untagged", s.DominantExitHostname)
			}
			// One owner, tagged → write the preference the ACL already assumes.
			return &ReconcilerChange{
				Action:         "create",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				RuleCount:      s.TotalRules,
				NewTag:         s.OwnerCanonicalTag,
				Reason:         "missing-pref-owner-derived",
				ViaEnabled:     false, // B499: a derived row must not CLAIM strict mode
			}, true
		}
		if s.CanonicalTag == "" {
			// One (or more) rules name a relay, but its node carries no per-node
			// tag yet — the B77 autoupdater has not run, or the relay was just
			// added. B341: reported as a visible skip rather than the silent
			// `return nil, false` this used to be, because "this device has rules
			// and no preference" is actionable and was previously indistinguishable
			// from "everything is fine".
			return &ReconcilerChange{
				Action:         "skip",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				RuleCount:      s.TotalRules,
				NewTag:         s.DominantExitHostname,
				Reason:         "missing-pref-relay-untagged",
			}, true
		}
		// B279 (v1.5.46): never derive a preference FROM a class tag.
		//
		// On the live `aro` host the relay's only tag was
		// `tag:exit-node`; that class value was resolved here and
		// written as the device's preference, after which
		// TagToHostname read it back as the hostname "node" and the
		// "Use preferred" button rewrote 23 rules to a relay that
		// does not exist. "Any exit-node" is expressed by having NO
		// preference, not by storing a role. NormalizeExitNodeTag
		// already refuses to return a class tag, so this is the
		// belt-and-braces half of the same decision.
		if db.IsClassTag(s.CanonicalTag) {
			return nil, false
		}
		if s.DistinctExitNodes > 1 {
			// Split rules. The operator needs to
			// pick — log a skip change for
			// visibility.
			return &ReconcilerChange{
				Action:         "skip",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				RuleCount:      s.TotalRules,
				NewTag:         s.DominantExitHostname,
				Reason:         "missing-pref-split",
			}, true
		}
		// B345 (2026-10-03, measured live on cyborg) — THE OWNER WINS over a rule
		// that names a relay which does NOT serve the prefixes the rule covers.
		//
		// Live case: cyborg had 10 youtube subnets with «авто» (exit_node_id='') and
		// ONE duplicate `youtube.com` domain rule naming **karolina**, while
		// `prefix_owner` said **emilia** owned all ten prefixes — and emilia was the
		// only node advertising them (37 routes, all approved; karolina advertised
		// none of them). The reconciler pinned the DEVICE to the relay the RULE
		// named, so `device_exit_node_prefs` said karolina while every per-CIDR ACL
		// pin (and the actual route) said emilia. headscale treats `via` as a
		// permission FILTER, so the device's chosen exit node did not serve the
		// destinations its own grants allowed: YouTube stayed unreachable no matter
		// how many rules the operator added.
		//
		// B275 made `prefix_owner` the authority for the DESTINATION half; the
		// DEVICE half must not contradict it, or the two halves of one decision name
		// different relays again — the exact failure B276 exists to prevent. So when
		// the covered prefixes have exactly ONE owner and that owner is tagged, the
		// owner's tag is what gets written, and the reason names the override.
		if s.OwnerDistinct == 1 && s.OwnerCanonicalTag != "" && s.OwnerCanonicalTag != s.CanonicalTag {
			return &ReconcilerChange{
				Action:         "create",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				NewTag:         s.OwnerCanonicalTag,
				RuleCount:      s.TotalRules,
				Reason:         "owner-overrides-rule-relay",
				ViaEnabled:     false, // B499: a derived row must not CLAIM strict mode
			}, true
		}
		// Unanimous → CREATE.
		return &ReconcilerChange{
			Action:         "create",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			NewTag:         s.CanonicalTag,
			RuleCount:      s.TotalRules,
			Reason:         "missing-pref-unanimous",
			ViaEnabled:     false, // B499: a derived row must not CLAIM strict mode
		}, true
	}
	// Case 2: existing pref. We may need to UPDATE (stale tag)
	// or no-op. B277.4 (2026-09-21): the previous branch also
	// re-enabled `via_enabled=true` when the operator had
	// explicitly disabled it — the justification was "the V061
	// migration skipped via=1 re-enable for unresolved rows,
	// this is the catch-up". But the operator's explicit
	// via_enabled=false is now (post-v1.5.0) a deliberate
	// choice (Android compatibility: `via=` policies fail on
	// older Tailscale clients). Re-enabling it silently
	// contradicts the operator's intent. The pre-B277.4
	// behaviour is preserved as a separate audit-event-only
	// skip so the operator can still see the catch-up case in
	// logs, but no UPDATE is issued.
	//
	// B345 (2026-10-03, measured live on cyborg) — AN EXISTING PREFERENCE THAT
	// NAMES A NON-OWNER MUST BE REPAIRED, not preserved.
	//
	// `device_exit_node_prefs` said `tag:dev-infra-karolina` while `prefix_owner`
	// said **emilia** owned all ten of cyborg's youtube prefixes and emilia was the
	// only node advertising them. The pref had been written from a duplicate
	// `youtube.com` rule that named karolina, and the "stale tag" branch below then
	// kept it in step with that rule on every tick — so the device's exit node was
	// the one relay that could NOT serve the destinations its own ACL grants
	// allowed. A `via` pin is a filter: the symptom is "YouTube does not open no
	// matter which rules I add".
	//
	// When the covered prefixes have exactly ONE owner and it is tagged, that owner
	// is the desired tag; a difference from the stored value is an UPDATE whose
	// reason names the override, so the journal shows the repair instead of a silent
	// "stale-tag" flip in the wrong direction.
	//
	// B356 (2026-10-07) — AN UNUSABLE PREFERRED RELAY IS THE OTHER HALF OF THE SAME
	// RULE, and it is asked FIRST.
	//
	// "The owner disagrees with the preference" and "the preference names a relay
	// that cannot carry traffic" are two ways to say the device is pinned to a relay
	// that serves nothing, and the second one has no owner to compare against: a
	// relay that is offline (or whose 0.0.0.0/0 route lost its approval) is removed
	// from the healthy set, so the assignment table moves its prefixes away and
	// `OwnerCanonicalTag` is *by construction* different — but only when the
	// device's own rules cover prefixes with a single owner. When they do not (no
	// rules left, split owners, untagged owner) the row stayed exactly where it was,
	// forever, and the device was filtered into a black hole.
	//
	// Provenance decides what may happen:
	//   - derived (`set_by_user_id = 0`) → re-point to the owner the data plane
	//     chose, with a named reason; every way of NOT being able to decide is a
	//     NAMED skip rather than a silent `return nil, false`.
	//   - human (`set_by_user_id != 0`) → leave the value ALONE and surface the
	//     consequence (named skip + notification + audit). A human pin to a dead
	//     relay is exactly the state that broke the operator's device, so it must be
	//     visible, and it must not be silently undone either.
	if s.TotalRules == 0 && s.ExistingPrefVia && s.PrefRelayOwnershipKnown && !s.PrefRelayOwnsPrefix {
		// B361 (2026-10-07) — THE DEVICE WITH NO RULES OF ITS OWN, pinned to a
		// relay that serves nothing (the a71 case verbatim).
		//
		// Such a device used to fall into the `stale-pref-no-owner` branch below
		// when its relay was unusable, and into a bare `return nil, false` (an
		// invisible no-op) when the relay was merely OWNERLESS — emilia was
		// `online` with two advertised defaults and zero rows in `prefix_owner`,
		// so B356's monitoring predicate said "fine" while the per-device
		// `autogroup:internet` grant carried `via=[emilia]` and filtered the
		// device away from every destination karolina had taken over.
		//
		// The honest statement is not "we cannot decide" but "this preference
		// cannot be satisfied": the device has no rules whose prefixes could be
		// compared against an owner, so its egress depends ENTIRELY on what that
		// relay advertises, and that relay advertises nothing of the tailnet's
		// routing. Reported with its own named reason, never rewritten here — the
		// stored row survives untouched and only the PIN is withheld
		// (`acl.servesNothing`).
		return &ReconcilerChange{
			Action:         "skip",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			OldTag:         s.ExistingPrefTag,
			NewTag:         s.OwnerCanonicalTag,
			RuleCount:      0,
			Reason:         "stale-pref-no-rules",
			SetByUserID:    s.ExistingPrefSetByUserID,
			RelayState:     s.PrefRelayState,
		}, true
	}
	if s.PrefRelayKnown && !s.PrefRelayUsable {
		// B465 — A STALE MEASUREMENT IS NOT A VERDICT. Before any branch below may say
		// "your pin is stale", the health row has to be recent enough to describe the
		// relay NOW. Measured live: an alert announced «пин на exit-узел устарел …
		// состояние узла: offline» for `karolina` while headscale and the monitor both
		// had it online (the row had been restored hours earlier and never refreshed).
		// The dangerous direction is the same as B356's: the engine acts on the
		// preference, so acting on an old reading is acting on nothing.
		//
		// Reported as its own reason — never silently ignored, never rewritten.
		if !s.PrefRelayFresh {
			// Name the relay the operator has to look at: the pref's own hostname when the
			// collector filled it, else the tag's hostname, so the message is never blank.
			unmeasured := s.PrefRelayHostname
			if unmeasured == "" {
				unmeasured = strings.ToLower(strings.TrimSpace(TagToHostname(s.ExistingPrefTag)))
			}
			return stalePrefSkip(s, "stale-pref-relay-unmeasured", unmeasured)
		}
		if s.ExistingPrefSetByUserID != 0 {
			return &ReconcilerChange{
				Action:         "skip",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				OldTag:         s.ExistingPrefTag,
				NewTag:         s.OwnerCanonicalTag,
				RuleCount:      s.TotalRules,
				Reason:         "stale-pref-human-pinned",
				SetByUserID:    s.ExistingPrefSetByUserID,
				RelayState:     s.PrefRelayState,
			}, true
		}
		switch {
		case s.OwnerDistinct == 0:
			// Nothing in the assignment table covers this device's prefixes, so
			// there is no owner to move the row to. Reported, not swallowed.
			return stalePrefSkip(s, "stale-pref-no-owner", "")
		case s.OwnerDistinct > 1:
			// Several relays serve the device's prefixes: pinning it to one of them
			// would break the others. The operator picks.
			return stalePrefSkip(s, "stale-pref-owner-split", s.DominantExitHostname)
		case s.OwnerCanonicalTag == "":
			// One owner, but it carries no per-node tag yet — writing a class tag
			// here is the B279 defect.
			return stalePrefSkip(s, "stale-pref-owner-untagged", s.DominantExitHostname)
		case tagsNameSameRelay(s.OwnerCanonicalTag, s.ExistingPrefTag):
			// The data plane still gives these prefixes to the very relay the
			// preference names, even though our health snapshot calls it unusable.
			// Moving the row would contradict the destination half, so it stays —
			// but the contradiction is named so the operator can look at the relay.
			// (`tagsNameSameRelay`, not a string compare: the tag FORM may differ
			// while the relay is the same, and a "move" that lands on the same relay
			// would be a failover label on a normalisation.)
			return stalePrefSkip(s, "stale-pref-owner-is-pref-relay", s.OwnerCanonicalTag)
		}
		return &ReconcilerChange{
			Action:         "update",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			OldTag:         s.ExistingPrefTag,
			NewTag:         s.OwnerCanonicalTag,
			RuleCount:      s.TotalRules,
			Reason:         "stale-pref-relay-unusable",
			RelayState:     s.PrefRelayState,
			ViaEnabled:     s.ExistingPrefVia,
		}, true
	}
	if s.OwnerDistinct == 1 && s.OwnerCanonicalTag != "" && s.OwnerCanonicalTag != s.ExistingPrefTag {
		if s.ExistingPrefSetByUserID != 0 && !tagsNameSameRelay(s.ExistingPrefTag, s.OwnerCanonicalTag) {
			// B356: a preference a HUMAN chose is not the engine's to rewrite. B345
			// repaired this shape unconditionally, which is the behaviour this
			// report's item 2 forbids — the repair itself stays for derived rows
			// (that is the live cyborg fix), and the operator's own pin is surfaced
			// with its consequence instead.
			//
			// `tagsNameSameRelay` is the exception that must survive: a legacy tag
			// form of the SAME relay (`tag:exit-emilia`) is not a change of exit
			// node, and refusing to normalise it would break the very relay the
			// human picked (headscale knows no `tag:exit-<host>`).
			return &ReconcilerChange{
				Action:         "skip",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				OldTag:         s.ExistingPrefTag,
				NewTag:         s.OwnerCanonicalTag,
				RuleCount:      s.TotalRules,
				Reason:         "stale-pref-human-non-owner",
				SetByUserID:    s.ExistingPrefSetByUserID,
			}, true
		}
		return &ReconcilerChange{
			Action:         "update",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			OldTag:         s.ExistingPrefTag,
			NewTag:         s.OwnerCanonicalTag,
			RuleCount:      s.TotalRules,
			Reason:         "owner-overrides-rule-relay",
			ViaEnabled:     s.ExistingPrefVia,
		}, true
	}
	if s.CanonicalTag == "" {
		// B279 (v1.5.46): if the row itself holds a CLASS tag, repair
		// it — that value can never identify a node, and leaving it
		// in place keeps the phantom-hostname bug armed: the UI shows
		// a mismatch it cannot explain and offers a button that writes
		// the phantom into every rule.
		//
		// This is the automatic half of the live `aro` repair (the
		// operator's two prefs rows both held `tag:exit-node`).
		if db.IsClassTag(s.ExistingPrefTag) {
			return &ReconcilerChange{
				Action:         "clear",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				OldTag:         s.ExistingPrefTag,
				Reason:         "class-tag-pref-cleared",
			}, true
		}
		// Hostname was deleted from node_owner_map
		// (device unregistered). Don't clobber the
		// existing pref.
		return nil, false
	}
	if s.CanonicalTag == s.ExistingPrefTag {
		// Tag is canonical. NO-OP regardless of via_enabled.
		// (The pre-B277.4 code re-enabled via here; that
		// path is gone — see the doc comment above.)
		// We still log the via=0 case as a "skip" change
		// so the operator can see the audit trail without
		// us actually flipping the bit.
		if !s.ExistingPrefVia {
			return &ReconcilerChange{
				Action:         "skip",
				UserID:         s.UserID,
				Username:       s.Username,
				DeviceHostname: s.DeviceHostname,
				OldTag:         s.ExistingPrefTag,
				NewTag:         s.CanonicalTag,
				Reason:         "via-disabled-but-canonical",
			}, true
		}
		return nil, false
	}
	// Tag mismatch → UPDATE.
	//
	// B356 (2026-10-07) — a mismatch may mean two very different things, and only
	// one of them is the engine's business:
	//
	//	same relay, new tag form — `tag:exit-emilia` → `tag:dev-infra-emilia`.
	//	    A normalisation: the legacy form is not a tag headscale knows, so
	//	    leaving it would break the very relay the human picked. Always applied.
	//	a DIFFERENT relay — the dominant (or owning) relay of this device's rules
	//	    is not the relay the preference names, so a rewrite here would silently
	//	    move a human's choice of exit node. That is surfaced, never applied.
	//
	// Guarded rather than dropped so the derived rows keep the pre-B356
	// normalisation, which is what `stale-tag` has always meant.
	if s.ExistingPrefSetByUserID != 0 && !prefNamesSameRelayAsDominant(s) {
		return &ReconcilerChange{
			Action:         "skip",
			UserID:         s.UserID,
			Username:       s.Username,
			DeviceHostname: s.DeviceHostname,
			OldTag:         s.ExistingPrefTag,
			NewTag:         s.CanonicalTag,
			RuleCount:      s.TotalRules,
			Reason:         "stale-pref-human-non-owner",
			SetByUserID:    s.ExistingPrefSetByUserID,
		}, true
	}
	return &ReconcilerChange{
		Action:         "update",
		UserID:         s.UserID,
		Username:       s.Username,
		DeviceHostname: s.DeviceHostname,
		OldTag:         s.ExistingPrefTag,
		NewTag:         s.CanonicalTag,
		Reason:         "stale-tag",
		ViaEnabled:     s.ExistingPrefVia,
	}, true
}

// prefNamesSameRelayAsDominant reports whether the EXISTING preference names the
// same relay as the device's dominant rule relay — i.e. whether the only thing
// wrong with the stored value is its tag FORM.
//
// Used by the B356 provenance guard: a normalisation of the same relay may be
// applied to a human-set row, a change of relay may not.
func prefNamesSameRelayAsDominant(s DevicePrefState) bool {
	if s.ExistingPrefTag == "" || s.DominantExitHostname == "" {
		return false
	}
	return strings.EqualFold(TagToHostname(s.ExistingPrefTag), s.DominantExitHostname)
}

// tagsNameSameRelay reports whether two exit-node tags name the same relay, i.e.
// whether the difference between them is the tag FORM and not the exit node.
//
// B356: this is the one rewrite a human-set row may still receive. `tag:exit-emilia`
// and `tag:dev-infra-emilia` are the same relay before and after the B118 rename, and
// the legacy form is not a tag headscale knows — refusing to normalise it would break
// the relay the operator deliberately chose.
func tagsNameSameRelay(a, b string) bool {
	ha := strings.TrimSpace(TagToHostname(a))
	hb := strings.TrimSpace(TagToHostname(b))
	return ha != "" && hb != "" && strings.EqualFold(ha, hb)
}

// stalePrefSkip builds a VISIBLE skip for the B356 family: a device whose stored
// preference cannot be acted on, with the named reason the operator needs in order
// to know which decision is missing.
//
// `newTag` is the relay the planner WOULD have used (or the one it cannot judge) —
// carried for the log line and the page, empty when there is no candidate at all.
func stalePrefSkip(s DevicePrefState, reason, newTag string) (*ReconcilerChange, bool) {
	return &ReconcilerChange{
		Action:         "skip",
		UserID:         s.UserID,
		Username:       s.Username,
		DeviceHostname: s.DeviceHostname,
		OldTag:         s.ExistingPrefTag,
		NewTag:         newTag,
		RuleCount:      s.TotalRules,
		Reason:         reason,
		SetByUserID:    s.ExistingPrefSetByUserID,
		RelayState:     s.PrefRelayState,
		RelayCheckedAt: s.PrefRelayChecked,
	}, true
}
