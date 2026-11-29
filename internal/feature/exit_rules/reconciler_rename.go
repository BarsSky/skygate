package exit_rules

// reconciler_rename.go — v1.5.2 (B231) — preferred-exit
// hostname-rename migrator.
//
// The problem
// -----------
// `device_exit_node_prefs` is keyed on (user_id,
// device_hostname). When the operator renames a
// device in headscale (e.g. cyborg → cyborg-v2),
// `node_owner_map.hostname` gets updated to the new
// name, but the prefs row stays on the OLD hostname.
// The old pref is now invisible to /my/devices (which
// looks up by current hostname) and to the B229
// reconciler (which iterates pairs that exist in
// `device_rules` — but device_rules is keyed by
// `device_hostname` too, so rename also orphans the
// rules). The result: orphan pref + orphan rules +
// invisible device.
//
// B231 detects three classes of "orphan" prefs and
// reacts:
//
//   - ClassificationNormal:     the (user, hostname)
//                                pair has a matching
//                                node_owner_map row → no-op
//   - ClassificationRename:     the (user, hostname)
//                                pair is missing from
//                                node_owner_map, but
//                                there's exactly ONE
//                                other row with the same
//                                user_id and tag → it's
//                                a rename. AUTO-MIGRATE
//                                the pref to the new
//                                hostname (UPSERT new
//                                row, DELETE old row).
//                                Audit + Telegram
//                                alert (rate-limited).
//   - ClassificationAmbiguous:  the (user, hostname)
//                                pair is missing, and
//                                MULTIPLE rows match
//                                the same tag → operator
//                                has more than one device
//                                with the same preferred
//                                tag (rare). Do nothing
//                                automatically; log a
//                                "needs manual review"
//                                skip-change with the
//                                candidate hostnames.
//   - ClassificationOrphan:     the (user, hostname)
//                                pair is missing, and NO
//                                row matches the tag →
//                                the device was likely
//                                permanently deleted.
//                                Do NOT auto-delete (too
//                                dangerous — the operator
//                                might re-register the
//                                device with a slightly
//                                different tag, in which
//                                case the pref is the
//                                operator's only memory of
//                                "this user used to want
//                                emilia"). Write a
//                                "preferred_reconcile_orphan_candidate"
//                                audit row + send a
//                                rate-limited Telegram
//                                alert with the manual
//                                DELETE SQL.
//
// 2026-09-03: v1.5.2 (B231).

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// OrphanClassification — v1.5.2 (B231) — the verdict of
// classifyOrphanPref. The constant values are also used
// as keys in RenameMigration.Classification (string-
// comparable for the audit log + Telegram alert).
type OrphanClassification string

const (
	ClassificationNormal    OrphanClassification = "normal"
	ClassificationRename    OrphanClassification = "rename"
	ClassificationAmbiguous OrphanClassification = "ambiguous"
	ClassificationOrphan    OrphanClassification = "orphan"
)

// RenameMigration — v1.5.2 (B231) — single change the
// rename migrator applied (or would apply in dry-run
// mode). Returned from MigrateRenamedDevicePrefs so
// the caller (RunPreferredExitReconciler in
// handlers.go) can render a one-line summary per
// tick + pass the list to the optional Telegram
// alerter.
type RenameMigration struct {
	Classification   OrphanClassification
	UserID           int64
	Username         string
	OldHostname      string
	NewHostname      string // "" for Ambiguous + Orphan
	ExitNodeTag      string
	AmbiguousMatches []string // hostnames that share the tag (Ambiguous only)
	Applied          bool     // true if the live-mode write happened; false for dry-run
}

// RenameOrphanCandidate is the in-memory shape of one
// (user, device) pref row's input to the decision
// function. The DB-touching MigrateRenamedDevicePrefs
// populates a list of these and calls
// ClassifyRenameMigration per item; the pure
// classification is the unit-testable surface
// (mirrors B229's PlanDevicePrefChange).
type RenameOrphanCandidate struct {
	UserID      int64
	Username    string
	Hostname    string
	ExitNodeTag string
	// HasNodeOwnerMapRow is true if (user, hostname) is
	// in node_owner_map. Computed by the caller.
	HasNodeOwnerMapRow bool
	// CandidatesForRename is the list of (user, tag)
	// matches in node_owner_map that don't match the
	// current hostname. Computed by the caller via
	// SELECT hostname FROM node_owner_map WHERE
	// tagged_by_user_id = $1 AND tag = $2 AND hostname
	// <> $3. Empty → ClassificationOrphan. Length 1
	// → ClassificationRename. Length 2+ →
	// ClassificationAmbiguous.
	CandidatesForRename []string
}

// ClassifyRenameMigration is the pure decision function
// for the B231 rename migrator — given a candidate
// (pre-loaded by the caller with the two lookups
// against node_owner_map), return the verdict.
//
// 2026-09-03: v1.5.2 (B231).
func ClassifyRenameMigration(c RenameOrphanCandidate) OrphanClassification {
	if c.HasNodeOwnerMapRow {
		return ClassificationNormal
	}
	if len(c.CandidatesForRename) == 0 {
		return ClassificationOrphan
	}
	if len(c.CandidatesForRename) == 1 {
		return ClassificationRename
	}
	return ClassificationAmbiguous
}

// MigrateRenamedDevicePrefs — v1.5.2 (B231) — the
// DB-touching orchestrator. Walks every row in
// `device_exit_node_prefs` and classifies it via
// ClassifyRenameMigration. For ClassificationRename
// rows, applies the rename (UPSERT new row + DELETE
// old row) in live mode, or just logs in dry-run
// mode. For Ambiguous + Orphan, writes audit_log +
// (rate-limited) Telegram alert.
//
// Inherits the live/dry-run gate from
// SKYGATE_PREFERRED_RECONCILER_LIVE (same as the main
// B229 reconciler). Disabled by env. The DB-backed
// on/off toggle (B231 UI) gates the whole
// RunPreferredExitReconciler goroutine — if it's off,
// the rename migrator doesn't run either.
//
// 2026-09-03: v1.5.2 (B231).
func (s *Service) MigrateRenamedDevicePrefs(ctx context.Context, n ReconcilerNotifier) ([]RenameMigration, error) {
	if n == nil {
		n = noopNotifier{}
	}
	live := PreferredExitReconcilerLive()
	usernameCache := make(map[int64]string)

	// B530.1: the input list comes from the store (and it is NOT ListAllPrefs —
	// that one joins portal_users and would drop a preference whose user row is
	// missing; the rename pass must see every row with a real hostname).
	prefs, err := s.prefStore().PrefsForRename(ctx)
	if err != nil {
		return nil, fmt.Errorf("rename-migrator: list prefs: %w", err)
	}

	var changes []RenameMigration
	now := time.Now()

	for _, p := range prefs {
		username := usernameCache[p.userID]
		if username == "" {
			username, _ = s.prefStore().Username(ctx, p.userID)
			usernameCache[p.userID] = username
		}

		cand := s.classifyRenamePref(ctx, p.userID, username, p.hostname, p.exitNodeTag)
		verdict := ClassifyRenameMigration(cand)

		switch verdict {
		case ClassificationNormal:
			// No-op. The (user, hostname) pair is
			// in node_owner_map as expected.
			continue
		case ClassificationRename:
			newHost := cand.CandidatesForRename[0]
			m := RenameMigration{
				Classification: ClassificationRename,
				UserID:         p.userID,
				Username:       username,
				OldHostname:    p.hostname,
				NewHostname:    newHost,
				ExitNodeTag:    p.exitNodeTag,
			}
			if !live {
				log.Printf("preferred-reconciler: DRY-RUN would MIGRATE pref user=%s old=%s new=%s tag=%s",
					username, p.hostname, newHost, p.exitNodeTag)
				m.Applied = false
			} else {
				rulesAffected, err := s.applyRenameMigration(ctx, p.userID, p.hostname, newHost, p.exitNodeTag)
				if err != nil {
					log.Printf("preferred-reconciler: MIGRATE pref user=%s old=%s new=%s FAILED: %v",
						username, p.hostname, newHost, err)
					continue
				}
				m.Applied = true
				_ = s.prefStore().Audit(
					"preferred_reconcile_migrated",
					fmt.Sprintf("MIGRATE pref user=%s old_hostname=%s new_hostname=%s tag=%s rules_cascaded=%d reason=hostname-rename",
						username, p.hostname, newHost, p.exitNodeTag, rulesAffected),
					"headscale_node", p.hostname)
				log.Printf("preferred-reconciler: MIGRATE pref user=%s old=%s new=%s tag=%s rules_cascaded=%d",
					username, p.hostname, newHost, p.exitNodeTag, rulesAffected)
				if shouldAlert(p.hostname, "rename", now) {
					sendPreferredExitAlert(n, PreferredExitAlertInput{
						Action: PrefActionMigrate, Hostname: p.hostname, NewHostname: newHost,
						Username: username, NewTag: p.exitNodeTag,
						Reason: "hostname-rename", Rules: rulesAffected, UserID: p.userID,
					})
				}
			}
			changes = append(changes, m)
		case ClassificationAmbiguous:
			m := RenameMigration{
				Classification:   ClassificationAmbiguous,
				UserID:           p.userID,
				Username:         username,
				OldHostname:      p.hostname,
				ExitNodeTag:      p.exitNodeTag,
				AmbiguousMatches: cand.CandidatesForRename,
			}
			// No auto-apply for Ambiguous. Just
			// log + alert + audit. The operator
			// picks the right one manually on
			// /my/devices (or via SQL).
			_ = s.prefStore().Audit(
				"preferred_reconcile_ambiguous",
				fmt.Sprintf("AMBIGUOUS pref user=%s hostname=%s tag=%s candidates=%v (operator has multiple devices with the same tag — needs manual review)",
					username, p.hostname, p.exitNodeTag, cand.CandidatesForRename),
				"headscale_node", p.hostname)
			log.Printf("preferred-reconciler: AMBIGUOUS pref user=%s hostname=%s tag=%s candidates=%v — needs manual review",
				username, p.hostname, p.exitNodeTag, cand.CandidatesForRename)
			if shouldAlert(p.hostname, "ambiguous", now) {
				sendPreferredExitAlert(n, PreferredExitAlertInput{
					Action: PrefActionAmbiguous, Hostname: p.hostname, Username: username,
					NewTag: p.exitNodeTag, Reason: "multiple devices share the preferred tag",
					Candidates: strings.Join(cand.CandidatesForRename, ", "), UserID: p.userID,
				})
			}
			changes = append(changes, m)
		case ClassificationOrphan:
			m := RenameMigration{
				Classification: ClassificationOrphan,
				UserID:         p.userID,
				Username:       username,
				OldHostname:    p.hostname,
				ExitNodeTag:    p.exitNodeTag,
			}
			// No auto-DELETE. Just log + alert +
			// audit. The operator runs the manual
			// DELETE via SQL.
			_ = s.prefStore().Audit(
				"preferred_reconcile_orphan_candidate",
				fmt.Sprintf("ORPHAN pref user=%s hostname=%s tag=%s (no device with this hostname in node_owner_map, no tag match either — likely deleted device)\nManual cleanup: DELETE FROM device_exit_node_prefs WHERE user_id=%d AND device_hostname='%s'",
					username, p.hostname, p.exitNodeTag, p.userID, p.hostname),
				"headscale_node", p.hostname)
			log.Printf("preferred-reconciler: ORPHAN pref user=%s hostname=%s tag=%s — manual cleanup required",
				username, p.hostname, p.exitNodeTag)
			if shouldAlert(p.hostname, "orphan", now) {
				sendPreferredExitAlert(n, PreferredExitAlertInput{
					Action: PrefActionOrphan, Hostname: p.hostname, Username: username,
					NewTag: p.exitNodeTag, Reason: "device is not in headscale and no tag matched",
					UserID: p.userID,
				})
			}
			changes = append(changes, m)
		}
	}

	return changes, nil
}

// classifyRenamePref does the two DB lookups the pure
// ClassifyRenameMigration needs. We factor this out so
// the pure function stays testable without a DB
// (mirrors the B229 collectDevicePrefState +
// PlanDevicePrefChange split).
//
// Lookups:
//  1. node_owner_map.tagged_by_user_id = $1 AND
//     LOWER(hostname) = LOWER($2) → IsRowPresent
//  2. node_owner_map.tagged_by_user_id = $1 AND tag
//     = $3 AND LOWER(hostname) <> LOWER($2) → the
//     rename candidates (hostnames that share the
//     same tag under the same user)
//
// We LOWER both sides so the rename-detection
// tolerates case drift in node_owner_map (the B77
// autoupdater lowercases the tag, but the hostname
// is stored verbatim from headscale's givenName —
// which can be "CYBORG" or "cyborg" depending on
// what the client sent at register time).
//
// 2026-09-03: v1.5.2 (B231).
func (s *Service) classifyRenamePref(ctx context.Context, userID int64, username, hostname, exitNodeTag string) RenameOrphanCandidate {
	cand := RenameOrphanCandidate{
		UserID:      userID,
		Username:    username,
		Hostname:    hostname,
		ExitNodeTag: exitNodeTag,
	}
	// Lookup 1: does (user, hostname) exist in
	// node_owner_map? (case-insensitive on hostname
	// — B175 backfill uses LOWER(hostname) for
	// comparison; we follow suit.)
	// B530.1: the two classification lookups are store methods now; a failed read
	// keeps the pre-refactor meaning ("no row" / "no candidates").
	present, _ := s.prefStore().HasNodeOwnerRow(ctx, userID, hostname)
	cand.HasNodeOwnerMapRow = present
	if cand.HasNodeOwnerMapRow {
		// No need to look for rename candidates.
		return cand
	}
	// Lookup 2: rename candidates — same user +
	// same tag, different hostname. We need this
	// even when exitNodeTag is the legacy form
	// (e.g. "tag:exit-emilia" from a pre-B188
	// row), because the rename detection works on
	// tag equality. The migration's UPSERT will
	// NormalizeExitNodeTag the new hostname's tag
	// via the B188 contract.
	candidates, err := s.prefStore().RenameCandidates(ctx, userID, exitNodeTag, hostname)
	if err != nil {
		log.Printf("preferred-reconciler: rename-candidates for %s/%s: %v", username, hostname, err)
		return cand
	}
	cand.CandidatesForRename = append(cand.CandidatesForRename, candidates...)
	return cand
}

// applyRenameMigration is the live-mode write. The
// rename is a 2-step: UPSERT the new (user, hostname)
// row + DELETE the old row. We use a transaction so
// the rename is atomic (no half-state where the
// device is on neither hostname).
//
// We also re-enable via_enabled=1 (the B229 catch-up
// behavior — the operator's pin intent is preserved).
//
// v1.5.45 (B-rename-rules): the same transaction also
// UPDATE-s every device_rules row for the user where
// exit_node_id = oldHost OR device_hostname = oldHost —
// without this, the rule's denormalised columns stay
// stale and the ACL `via:` clause keeps pointing at the
// old host. Returns the count of migrated rules so the
// caller can audit-log the cascade.
//
// 2026-09-03: v1.5.2 (B231).
func (s *Service) applyRenameMigration(ctx context.Context, userID int64, oldHost, newHost, exitNodeTag string) (int64, error) {
	// Resolve the canonical tag for the NEW
	// hostname (might differ from exitNodeTag if
	// exitNodeTag is the legacy form). If we can't
	// resolve, fall back to the stored tag
	// (defensive — the rename is still semantically
	// correct, the canonical upgrade will happen on
	// the next main-reconcile tick).
	canonical := exitNodeTag
	if tag, err := s.prefStore().NormalizeTag(newHost); err == nil && tag != "" {
		canonical = tag
	}
	// B530.1: the three statements and their transaction live behind the store; the
	// tag resolution above stays here because it needs NormalizeTag, not SQL.
	rulesAffected, err := s.prefStore().MigratePrefRows(ctx, userID, oldHost, newHost, canonical)
	if err != nil {
		return 0, fmt.Errorf("rename-migrator: %w", err)
	}
	return rulesAffected, nil
}
