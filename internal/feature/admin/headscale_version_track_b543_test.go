// headscale_version_track_b543_test.go — B543 (2026-11-30)
//
// «стоит этот механизм сделать отслеживаемым, потому что позволит ориентироваться если
// обновление пройдёт не от skygate».
//
// The page already detected (B297) and declared (B542) the version. What it could not say is
// "the version CHANGED, from X to Y, at T" — so an out-of-band upgrade wore exactly the face
// of a version that never moved. These tests pin the tracking rules without a database:
// the pure line builder and the age formatter. (The store half is exercised by the audit and
// the render test in internal/handlers.)
package admin

import (
	"testing"
	"time"
)

// TestB543_ChangeLineAppearsOnlyForARealChange — a first observation, an unchanged
// version and an unknown version must not produce a «изменение» banner.
func TestB543_ChangeLineAppearsOnlyForARealChange(t *testing.T) {
	format := func(lang, from, to string) string { return lang + ":" + from + "->" + to }
	cases := []struct {
		name string
		tr   versionTrack
		want string
	}{
		{"a real change", versionTrack{Changed: true, From: "0.29.6", To: "0.29.7"}, "ru:0.29.6->0.29.7"},
		{"first observation", versionTrack{Changed: false, To: "0.29.7"}, ""},
		{"unchanged", versionTrack{Changed: false, To: "0.29.7", At: "2026-11-30T10:00:00Z"}, ""},
		{"empty", versionTrack{}, ""},
	}
	for _, c := range cases {
		if got := VersionChangeLine(c.tr, "ru", format); got != c.want {
			t.Errorf("%s: VersionChangeLine = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestB543_VersionAgeIsAStampOrNothing — the hint must never print a broken timestamp.
func TestB543_VersionAgeIsAStampOrNothing(t *testing.T) {
	if got := versionAge(""); got != "" {
		t.Errorf("empty stamp produced %q", got)
	}
	if got := versionAge("not-a-time"); got != "" {
		t.Errorf("a broken stamp produced %q", got)
	}
	ts := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	if got := versionAge(ts); got == "" {
		t.Error("a valid stamp produced no date — the page would lose the «не менялась с …» hint")
	}
}
