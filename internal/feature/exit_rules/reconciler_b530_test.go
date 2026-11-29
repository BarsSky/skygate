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
