package exit_rules

// reconciler_b530_test.go — B530: the reconciler's data-layer boundary is a REAL seam.
//
// What this pins, and why it matters: before B530 the reconciler called internal/db directly in
// nineteen places, so "what does one reconcile tick write?" could only be answered by reading
// SQL or standing up a database. The store interface (pref_store_b530.go) makes the write path
// drivable by a fake, and these tests assert the WRITES themselves — that a create writes one
// preference and one audit row, that a stale skip audits WITHOUT writing, and that a dry-run
// writes nothing at all. A regression that "repairs" a device in dry-run mode, or that forgets
// the audit row the operator greps for, now fails here instead of in production.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"skygate/internal/db"
)

// fakePrefStore implements the nine methods the reconciler is allowed to use.
type fakePrefStore struct {
	prefs    []db.DeviceExitNodePref
	existing db.DeviceExitNodePref
	setCalls []string
	delCalls []string
	audits   []string
	health   []db.ExitNodeHealth
	owners   map[string]int
	prefixes map[string]string
	prefixOK bool

	// B530.1 additions: the subject set, the aggregation and the rename pass.
	rulePairs   []rulePair
	ruleGroups  []ruleGroup
	usernames   map[int64]string
	perUser     int
	renamePrefs []prefRow
	hasOwnerRow bool
	candidates  []string
	migrated    []string
	migrateErr  error
}

func (f *fakePrefStore) ListAllPrefs() ([]db.DeviceExitNodePref, error) { return f.prefs, nil }

func (f *fakePrefStore) GetPref(userID int64, hostname string) (db.DeviceExitNodePref, error) {
	return f.existing, nil
}

func (f *fakePrefStore) SetPref(userID int64, hostname, tag string, setByUserID int64, viaEnabled bool) error {
	f.setCalls = append(f.setCalls, fmt.Sprintf("%d/%s=%s via=%t by=%d", userID, hostname, tag, viaEnabled, setByUserID))
	return nil
}

func (f *fakePrefStore) DeletePref(userID int64, hostname string) error {
	f.delCalls = append(f.delCalls, fmt.Sprintf("%d/%s", userID, hostname))
	return nil
}

func (f *fakePrefStore) OwnerTagCounts(userID int64, hostname string) (map[string]int, error) {
	return f.owners, nil
}

func (f *fakePrefStore) NormalizeTag(hostname string) (string, error) {
	return "tag:dev-infra-" + hostname, nil
}

func (f *fakePrefStore) ListRelayHealth() ([]db.ExitNodeHealth, error) { return f.health, nil }

func (f *fakePrefStore) OwnerTagsByPrefix() (map[string]string, bool) {
	return f.prefixes, f.prefixOK
}

func (f *fakePrefStore) Audit(action, detail, targetType, targetID string) error {
	f.audits = append(f.audits, action+" "+targetType+" "+targetID)
	return nil
}

func (f *fakePrefStore) ListRulePairs(ctx context.Context) ([]rulePair, error) {
	return f.rulePairs, nil
}

func (f *fakePrefStore) Username(ctx context.Context, userID int64) (string, error) {
	return f.usernames[userID], nil
}

func (f *fakePrefStore) CountPerUserPrefs(ctx context.Context) (int, error) {
	return f.perUser, nil
}

func (f *fakePrefStore) RuleGroups(ctx context.Context, userID int64, hostname string) ([]ruleGroup, error) {
	return f.ruleGroups, nil
}

func (f *fakePrefStore) PrefsForRename(ctx context.Context) ([]prefRow, error) {
	return f.renamePrefs, nil
}

func (f *fakePrefStore) HasNodeOwnerRow(ctx context.Context, userID int64, hostname string) (bool, error) {
	return f.hasOwnerRow, nil
}

func (f *fakePrefStore) RenameCandidates(ctx context.Context, userID int64, tag, hostname string) ([]string, error) {
	return f.candidates, nil
}

func (f *fakePrefStore) MigratePrefRows(ctx context.Context, userID int64, oldHost, newHost, canonicalTag string) (int64, error) {
	if f.migrateErr != nil {
		return 0, f.migrateErr
	}
	f.migrated = append(f.migrated, fmt.Sprintf("%d:%s->%s=%s", userID, oldHost, newHost, canonicalTag))
	return int64(len(f.migrated)), nil
}

// change builds the minimal ReconcilerChange the apply tail reads.
func change(action, reason string) *ReconcilerChange {
	return &ReconcilerChange{
		UserID:         7,
		Username:       "skyadmin",
		DeviceHostname: "skyworker",
		Action:         action,
		Reason:         reason,
		OldTag:         "tag:dev-infra-karolina",
		NewTag:         "tag:dev-infra-emilia",
		ViaEnabled:     true,
		RuleCount:      2,
	}
}

// TestB530_ApplyTailRunsAgainstAFakeStore is the seam itself: every branch that WRITES does it
// through the store, and the audit row the operator greps for is part of the write.
func TestB530_ApplyTailRunsAgainstAFakeStore(t *testing.T) {
	ResetAlertThrottle()
	store := &fakePrefStore{}
	svc := &Service{prefs: store}

	svc.applyReconcilerChange(context.Background(), change("create", "derived-create"), true, nil)
	svc.applyReconcilerChange(context.Background(), change("update", "stale-tag"), true, nil)
	svc.applyReconcilerChange(context.Background(), change("clear", "class-tag-pref-cleared"), true, nil)

	if len(store.setCalls) != 2 {
		t.Fatalf("create+update must write TWO preferences through the store, got %v", store.setCalls)
	}
	if store.setCalls[0] != "7/skyworker=tag:dev-infra-emilia via=true by=0" {
		t.Fatalf("create wrote %q, want the planned tag with the planned flag and the system actor", store.setCalls[0])
	}
	if len(store.delCalls) != 1 || store.delCalls[0] != "7/skyworker" {
		t.Fatalf("clear must delete exactly the (user, device) row, got %v", store.delCalls)
	}
	if len(store.audits) != 3 {
		t.Fatalf("every live change must leave ONE audit row (create/update/clear), got %v", store.audits)
	}
	for _, a := range store.audits {
		if a != "preferred_exit_reconciled headscale_node skyworker" {
			t.Fatalf("audit row %q does not carry the action/target the operator greps for", a)
		}
	}
}

// TestB530_DryRunWritesNothing pins the other half: the same plan with live=false must produce
// no preference write and no audit row. A boundary that let a dry-run write would be worse than
// no boundary at all.
func TestB530_DryRunWritesNothing(t *testing.T) {
	ResetAlertThrottle()
	store := &fakePrefStore{}
	svc := &Service{prefs: store}

	for _, action := range []string{"create", "update", "clear"} {
		svc.applyReconcilerChange(context.Background(), change(action, "dry-run"), false, nil)
	}
	if len(store.setCalls) != 0 || len(store.delCalls) != 0 || len(store.audits) != 0 {
		t.Fatalf("dry-run wrote through the store: sets=%v dels=%v audits=%v",
			store.setCalls, store.delCalls, store.audits)
	}
}

// TestB530_StaleSkipAuditsWithoutWriting: a B356 stale preference is reported, not repaired.
// The report is an audit row (the durable trail), and the stored preference is UNCHANGED —
// that distinction is the whole reason the family exists.
func TestB530_StaleSkipAuditsWithoutWriting(t *testing.T) {
	ResetAlertThrottle()
	store := &fakePrefStore{}
	svc := &Service{prefs: store}

	ch := change("skip", "stale-pref-relay-unusable")
	ch.RelayState = "offline"
	svc.applyReconcilerChange(context.Background(), ch, true, nil)

	if len(store.setCalls) != 0 || len(store.delCalls) != 0 {
		t.Fatalf("a stale preference must NOT be written: sets=%v dels=%v", store.setCalls, store.delCalls)
	}
	if len(store.audits) != 1 || store.audits[0] != "preferred_exit_reconciled headscale_node skyworker" {
		t.Fatalf("a stale preference must still leave its audit row, got %v", store.audits)
	}
}

// TestB530_ReadsGoThroughTheStore: the health snapshot is read through the seam too, and the
// mapping keeps B273's predicate (usable = the shared monitoring verdict, not `state ==
// "online"`).
func TestB530_ReadsGoThroughTheStore(t *testing.T) {
	store := &fakePrefStore{health: []db.ExitNodeHealth{
		{Hostname: "Emilia", State: "untagged", LastCheckAt: time.Now()},
	}}
	got := loadRelayHealth(store)
	rv, ok := got["emilia"]
	if !ok {
		t.Fatalf("the health read did not go through the store (or lost the lowercase key): %v", got)
	}
	if !rv.Known || !rv.Usable || !rv.Fresh {
		t.Fatalf("an untagged-but-working relay must read as usable and fresh, got %+v", rv)
	}
}

// TestB530_1_SubjectSetAndAggregationGoThroughTheStore: the pass's two AGGREGATE reads — the
// subject set (enabled rule pairs) and the dominant-relay grouping — are store methods now, so
// the state the planner sees can be scripted without a database. This is the half B530 step 1
// left frozen at 9 raw call sites.
func TestB530_1_SubjectSetAndAggregationGoThroughTheStore(t *testing.T) {
	store := &fakePrefStore{
		ruleGroups: []ruleGroup{
			{exitNodeID: "", count: 3},       // the B341.1 empty group: not a relay
			{exitNodeID: "emilia", count: 5}, // the dominant relay
			{exitNodeID: "karolina", count: 2},
		},
		existing: db.DeviceExitNodePref{ExitNodeTag: "tag:dev-infra-karolina", ViaEnabled: true},
	}
	svc := &Service{prefs: store}

	state, err := svc.collectDevicePrefState(context.Background(), 7, "skyadmin", "skyworker", nil, nil, false)
	if err != nil {
		t.Fatalf("collectDevicePrefState: %v", err)
	}
	if state.TotalRules != 10 {
		t.Fatalf("TotalRules = %d, want 10 (3+5+2 from the store's groups)", state.TotalRules)
	}
	if state.DominantExitHostname != "emilia" {
		t.Fatalf("DominantExitHostname = %q, want emilia — the empty group must not shadow the first real relay", state.DominantExitHostname)
	}
	if state.DistinctExitNodes != 2 {
		t.Fatalf("DistinctExitNodes = %d, want 2 (the empty exit_node_id is NOT a relay)", state.DistinctExitNodes)
	}
	if state.ExistingPrefTag != "tag:dev-infra-karolina" || !state.ExistingPrefVia {
		t.Fatalf("the existing preference did not come from the store: %+v", state.ExistingPrefTag)
	}
}

// TestB530_1_RenameMigrationGoesThroughTheStore: the rename WRITE (the pref move plus the
// device_rules cascade, in one transaction) is a store method now, and the canonical tag is
// resolved before it — so the migration cannot run with the legacy tag form.
func TestB530_1_RenameMigrationGoesThroughTheStore(t *testing.T) {
	store := &fakePrefStore{}
	svc := &Service{prefs: store}

	affected, err := svc.applyRenameMigration(context.Background(), 7, "old-host", "new-host", "tag:exit-emilia")
	if err != nil {
		t.Fatalf("applyRenameMigration: %v", err)
	}
	if affected != 1 {
		t.Fatalf("affected = %d, want the count the store reported", affected)
	}
	if len(store.migrated) != 1 {
		t.Fatalf("the migration did not go through the store: %v", store.migrated)
	}
	want := "7:old-host->new-host=tag:dev-infra-new-host"
	if store.migrated[0] != want {
		t.Fatalf("migration call = %q, want %q — the CANONICAL tag must be resolved before the write", store.migrated[0], want)
	}
}
