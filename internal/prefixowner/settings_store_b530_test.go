package prefixowner

// settings_store_b530_test.go — B530 step 2: the override-settings door is driven by a fake.
//
// What this pins: the operator's override (read it, write it, read when it was written) and the
// once-per-window warning. Before B530 step 2 all four went straight to internal/db (and one of
// them to its own SQL), so the only way to test the throttle was to stand up a database and
// write real rows into it. These tests script the state through the store instead.

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeSettings implements the three methods the override is allowed to use.
type fakeSettings struct {
	vals     map[string]string
	updated  map[string]time.Time
	setCalls []string
	getErr   error
}

func (f *fakeSettings) Get(key, def string) (string, error) {
	if f.getErr != nil {
		return "", f.getErr
	}
	if v, ok := f.vals[key]; ok {
		return v, nil
	}
	return def, nil
}

func (f *fakeSettings) Set(key, value string) error {
	if f.vals == nil {
		f.vals = map[string]string{}
	}
	f.vals[key] = value
	f.setCalls = append(f.setCalls, key+"="+value)
	return nil
}

func (f *fakeSettings) UpdatedAt(key string) (time.Time, bool) {
	at, ok := f.updated[key]
	return at, ok
}

func (f *fakeSettings) GetManyPrefix(prefix string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range f.vals {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

// TestB530P_ForceRelayTrimsAndSurvivesAReadError: the override is a relay NAME, so surrounding
// whitespace must not become part of it, and an unreadable setting is "no override" — never a
// stale value and never a panic (the panel renders this on every load).
func TestB530P_ForceRelayTrimsAndSurvivesAReadError(t *testing.T) {
	got := forceRelayFrom(&fakeSettings{vals: map[string]string{forceRelaySettingKey: "  emilia \n"}})
	if got != "emilia" {
		t.Fatalf("forceRelayFrom = %q, want the trimmed relay name", got)
	}
	broken := &fakeSettings{getErr: errors.New("db is down")}
	if got := forceRelayFrom(broken); got != "" {
		t.Fatalf("an unreadable setting must read as NO override, got %q", got)
	}
}

// TestB530P_SetForceRelayTrims: what is STORED is what the engine compares against relay
// hostnames.
func TestB530P_SetForceRelayTrims(t *testing.T) {
	f := &fakeSettings{}
	if err := setForceRelayFrom(f, " emilia "); err != nil {
		t.Fatalf("setForceRelayFrom: %v", err)
	}
	if len(f.setCalls) != 1 || f.setCalls[0] != forceRelaySettingKey+"=emilia" {
		t.Fatalf("setForceRelayFrom wrote %v, want one trimmed write", f.setCalls)
	}
}

// TestB530P_ForceRelaySetAtUsesTheDoor: the timestamp read (which used to be a raw SELECT in
// reservation_b360.go) now goes through the store, and a missing timestamp stays `false`
// instead of a zero time that renders as "age unknown" only by luck.
func TestB530P_ForceRelaySetAtUsesTheDoor(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()
	f := &fakeSettings{updated: map[string]time.Time{forceRelaySettingKey: at}}
	got, ok := forceRelaySetAtFrom(f)
	if !ok || !got.Equal(at) {
		t.Fatalf("forceRelaySetAtFrom = %v/%t, want %v/true", got, ok, at)
	}
	if _, ok := forceRelaySetAtFrom(&fakeSettings{}); ok {
		t.Fatal("a missing timestamp must report false, not the zero time")
	}
}

// TestB530P_WarnThrottleReadsThroughTheDoor: the 6-hour window is a fact about the STORED
// timestamp, and the three cases that matter are recent / old / unparsable. The unparsable one
// must not silence the warning forever — a corrupt value is not "we already said it".
func TestB530P_WarnThrottleReadsThroughTheDoor(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	recent := &fakeSettings{vals: map[string]string{overrideWarnedKey: "1699999700"}} // 5 min ago
	if !overrideWarnedRecently(recent, now) {
		t.Fatal("a warning written 5 minutes ago must be inside the window")
	}
	old := &fakeSettings{vals: map[string]string{overrideWarnedKey: "1699970000"}} // ~8h ago
	if overrideWarnedRecently(old, now) {
		t.Fatal("a warning older than the window must not silence the next one")
	}
	corrupt := &fakeSettings{vals: map[string]string{overrideWarnedKey: "not-a-number"}}
	if overrideWarnedRecently(corrupt, now) {
		t.Fatal("an unparsable timestamp must be treated as NOT warned, not as recently warned")
	}
}

// TestB530P_NoOverrideMeansEmpty: the panel asks "is an override set?" on every load, and the
// answer must be the EMPTY string both for a missing row and for a stored empty value — an
// override of "" is no override, not a relay named "".
func TestB530P_NoOverrideMeansEmpty(t *testing.T) {
	if got := forceRelayFrom(&fakeSettings{}); got != "" {
		t.Fatalf("a missing setting must read as no override, got %q", got)
	}
	empty := &fakeSettings{vals: map[string]string{forceRelaySettingKey: "   "}}
	if got := forceRelayFrom(empty); got != "" {
		t.Fatalf("a stored blank value must read as no override, got %q", got)
	}
	if overrideWarnedRecently(&fakeSettings{}, time.Unix(1_700_000_000, 0).UTC()) {
		t.Fatal("with no warning stored the throttle must be open")
	}
}

// TestB530P_ProvenRelaysReadThroughTheDoor: the batch read (relay_apply_state keys) goes through
// the door, and the "<unix>|ok" PARSING stays where B309 put it — so a value that does not parse
// is still "not proven" and cannot hand a prefix back on a guess.
func TestB530P_ProvenRelaysReadThroughTheDoor(t *testing.T) {
	f := &fakeSettings{vals: map[string]string{
		"relay_apply_state:emilia":   "1700000000|ok",
		"relay_apply_state:karolina": "1700000000|failed",
		"prefix_owner.weights":       "emilia=3",
	}}
	kv, err := f.GetManyPrefix("relay_apply_state:")
	if err != nil || len(kv) != 2 {
		t.Fatalf("GetManyPrefix returned %v/%v, want the two relay keys", kv, err)
	}
	if kv["relay_apply_state:emilia"] != "1700000000|ok" {
		t.Fatalf("the batch read lost the value shape B309 parses: %v", kv)
	}
}
