// service_helper_status_b543_test.go — B543 (2026-11-30)
//
// «что с нативной версией перезапуска для vps (где sudo не требуется)».
//
// The native no-sudo door is the root-owned applier: one install (root, once), then the
// panel never needs sudo. But «armed» meant "two files exist", and three silent states hide
// behind that — a path unit that is not enabled, one that watches another directory, and
// one whose applier reads a third directory from its own conf. In each the page said
// «помощник установлен», the restart answered «запрос отправлен», and nothing happened.
//
// These tests drive every verdict through an injected checker (no systemd host needed) and
// prove the two consequences: a broken door is NOT usable, and the verdict names the piece.
package headscale

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// b543Checker builds an injected checker with one file set.
func b543Checker(manager, unit string, units map[string]string, enabled, active bool) helperChecker {
	return helperChecker{
		ReadFile: func(p string) ([]byte, error) {
			if body, ok := units[p]; ok {
				return []byte(body), nil
			}
			return nil, errors.New("no such file")
		},
		UnitState: func(context.Context, string) (bool, bool) { return enabled, active },
		PanelDir:  func() string { return "/var/lib/skygate/update" },
		Applier:   "/usr/local/lib/skygate/skygate-apply-service.sh",
		PathUnit:  "/etc/systemd/system/skygate-service.path",
		Manager:   manager,
	}
}

const b543UnitOK = `[Path]
PathExists=/var/lib/skygate/update/service.request.props
Unit=skygate-service.service
`

func b543Files(unit string) map[string]string {
	return map[string]string{
		"/usr/local/lib/skygate/skygate-apply-service.sh": "#!/bin/sh\n",
		"/etc/systemd/system/skygate-service.path":        unit,
	}
}

// TestB543_OKDoor — the healthy native install: no sudo needed from here on.
func TestB543_OKDoor(t *testing.T) {
	st := checkServiceHelper(context.Background(),
		b543Checker("systemd", b543UnitOK, b543Files(b543UnitOK), true, true))
	if st.Verdict != HelperOK || !st.Healthy() {
		t.Fatalf("verdict = %q (%s), want ok — the native no-sudo door is complete", st.Verdict, st.Detail)
	}
}

// TestB543_EachMissingPieceHasItsOwnVerdict — the four silent states, each named.
func TestB543_EachMissingPieceHasItsOwnVerdict(t *testing.T) {
	cases := []struct {
		name   string
		unit   string
		files  map[string]string
		enable bool
		active bool
		want   HelperVerdict
		// a fragment the Detail must contain, so the page can name the piece
		wantDetail string
	}{
		{
			name: "applier missing", unit: b543UnitOK,
			files:  map[string]string{"/etc/systemd/system/skygate-service.path": b543UnitOK},
			enable: true, active: true,
			want:       HelperApplierMissing,
			wantDetail: "skygate-apply-service.sh",
		},
		{
			name: "unit missing", unit: b543UnitOK,
			files:  map[string]string{"/usr/local/lib/skygate/skygate-apply-service.sh": "#!/bin/sh\n"},
			enable: true, active: true,
			want:       HelperUnitMissing,
			wantDetail: "skygate-service.path",
		},
		{
			name: "unit not enabled", unit: b543UnitOK, files: b543Files(b543UnitOK),
			enable: false, active: true,
			want: HelperUnitInactive, wantDetail: "enabled=false",
		},
		{
			name: "unit enabled but not running", unit: b543UnitOK, files: b543Files(b543UnitOK),
			enable: true, active: false,
			want: HelperUnitInactive, wantDetail: "active=false",
		},
		{
			name:   "unit watches another directory",
			unit:   "[Path]\nPathExists=/opt/other/update/service.request.props\n",
			files:  b543Files("[Path]\nPathExists=/opt/other/update/service.request.props\n"),
			enable: true, active: true,
			want:       HelperDirMismatch,
			wantDetail: "/opt/other/update",
		},
		{
			name: "unit declares no PathExists", unit: "[Path]\nUnit=skygate-service.service\n",
			files:  b543Files("[Path]\nUnit=skygate-service.service\n"),
			enable: true, active: true,
			want: HelperDirMismatch, wantDetail: "no PathExists",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := checkServiceHelper(context.Background(),
				b543Checker("systemd", c.unit, c.files, c.enable, c.active))
			if st.Verdict != c.want {
				t.Fatalf("verdict = %q, want %q (detail %q)", st.Verdict, c.want, st.Detail)
			}
			if st.Healthy() {
				t.Error("a broken door reported itself healthy — the panel would stage a request nobody fires")
			}
			if !strings.Contains(st.Detail, c.wantDetail) {
				t.Errorf("detail %q does not name %q", st.Detail, c.wantDetail)
			}
		})
	}
}

// TestB543_NotApplicableOutsideSystemd — docker/OpenRC/bare hosts must not be told to
// install a systemd path unit they cannot have.
func TestB543_NotApplicableOutsideSystemd(t *testing.T) {
	for _, mgr := range []string{"docker", "openrc", "none", ""} {
		st := checkServiceHelper(context.Background(),
			b543Checker(mgr, b543UnitOK, b543Files(b543UnitOK), true, true))
		if mgr == "" {
			// an unknown manager is verified like systemd (the checker is only called
			// when the manager is known; an empty one must not crash)
			continue
		}
		if st.Verdict != HelperNotApplicable {
			t.Errorf("manager %q: verdict = %q, want not_applicable", mgr, st.Verdict)
		}
	}
}

// TestB543_BrokenDoorIsNotAUsableCapability — the consequence that matters: the restart
// button must not be enabled by a door whose unit never fires.
func TestB543_BrokenDoorIsNotAUsableCapability(t *testing.T) {
	// A caps set that used to look "armed" (files present) but whose unit is inactive.
	caps := RestartCaps{
		Manager:      "systemd",
		HelperArmed:  false, // MeasureRestartCaps sets this from the VERDICT
		HelperStatus: ServiceHelperStatus{Verdict: HelperUnitInactive},
	}
	if caps.Mode() == RestartViaHelper {
		t.Fatal("an inactive path unit still opened the helper door")
	}
	if caps.Usable() {
		t.Error("the restart button would be enabled by a door that cannot fire")
	}
}

// TestB543_UnitWatchedDirParsing pins the parser the verdict depends on.
func TestB543_UnitWatchedDirParsing(t *testing.T) {
	cases := []struct{ in, want string }{
		{"[Path]\nPathExists=/var/lib/skygate/update/service.request.props\n", "/var/lib/skygate/update"},
		{"  PathExists=/srv/x/service.request.props  \n", "/srv/x"},
		{"[Path]\nUnit=skygate-service.service\n", ""},
		{"PathExists=\n", ""},
	}
	for _, c := range cases {
		if got := unitWatchedDir(c.in); got != c.want {
			t.Errorf("unitWatchedDir(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
