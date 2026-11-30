// service_helper_status_b543.go — B543 (2026-11-30)
//
// «что с нативной версией перезапуска для vps (где sudo не требуется)».
//
// The native no-sudo door IS the root-owned applier (B533): the operator runs the
// installer once, and from then on the panel drops a data-only request and the path
// unit does the privileged work — no sudo, no polkit, ever.
//
// BUT «armed» used to mean "two files exist". Three silent failures hide behind that:
//
//  1. the path unit file is there but NOT ENABLED/ACTIVE → the request is staged and
//     nothing ever fires (the install swallows `systemctl enable` with `|| true`);
//  2. PathExists points at a DIFFERENT directory than the one the panel writes to
//     (SKYGATE_UPDATE_DIR vs SKYGATE_UPDATE_STATE_PATH vs the default) → same symptom;
//  3. the applier reads its own update dir from /etc/skygate/service-helper.conf,
//     which can disagree with both.
//
// In every one of those the page said «привилегированный помощник установлен», the
// operator pressed restart, got a green «запрос отправлен», and nothing happened. This
// file measures the DOOR, not the files: each piece is verified and the verdict names
// the one that is missing, so the page can hand over exactly one command.
package headscale

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// HelperVerdict is the measured state of the native restart door.
type HelperVerdict string

const (
	// HelperOK — applier + path unit present, the unit is enabled AND active, and the
	// watched directory is the one the panel writes to.
	HelperOK HelperVerdict = "ok"
	// HelperApplierMissing — /usr/local/lib/skygate/skygate-apply-service.sh is absent.
	HelperApplierMissing HelperVerdict = "applier_missing"
	// HelperUnitMissing — skygate-service.path (or .service) is absent.
	HelperUnitMissing HelperVerdict = "unit_missing"
	// HelperUnitInactive — the unit exists but is not enabled/active, so nothing fires.
	HelperUnitInactive HelperVerdict = "unit_inactive"
	// HelperDirMismatch — the unit watches a directory the panel does not write to.
	HelperDirMismatch HelperVerdict = "dir_mismatch"
	// HelperNotApplicable — this host is not systemd (docker/OpenRC/bare); the path
	// unit does not exist by design.
	HelperNotApplicable HelperVerdict = "not_applicable"
)

// ServiceHelperStatus is the measured door plus the evidence behind the verdict.
type ServiceHelperStatus struct {
	Verdict HelperVerdict
	// ApplierPath / UnitPath are the resolved paths that were checked.
	ApplierPath string
	UnitPath    string
	// WatchedDir is parsed from the unit's PathExists=; PanelDir is where the panel
	// writes. They must be the same directory for the door to open.
	WatchedDir string
	PanelDir   string
	// Detail is a one-line reason for a non-ok verdict ("" when ok).
	Detail string
}

// Healthy reports whether the door may be used.
func (s ServiceHelperStatus) Healthy() bool { return s.Verdict == HelperOK }

// helperChecker is the injectable I/O of CheckServiceHelper: read a file, ask systemd
// whether the unit is enabled/active, and resolve the panel's request directory.
type helperChecker struct {
	ReadFile  func(string) ([]byte, error)
	UnitState func(ctx context.Context, unit string) (enabled, active bool)
	PanelDir  func() string
	Applier   string
	PathUnit  string
	Manager   string
}

// defaultHelperChecker is production: the real filesystem, systemctl, and the same
// request-path resolution the applier half uses.
func defaultHelperChecker(manager string) helperChecker {
	return helperChecker{
		ReadFile: os.ReadFile,
		UnitState: func(ctx context.Context, unit string) (bool, bool) {
			enabled := exec.CommandContext(ctx, "systemctl", "is-enabled", unit).Run() == nil
			active := exec.CommandContext(ctx, "systemctl", "is-active", unit).Run() == nil
			return enabled, active
		},
		PanelDir: func() string { return filepath.Dir(ServiceRequestPath()) },
		Applier:  serviceHelperPath(),
		PathUnit: servicePathUnit(),
		Manager:  manager,
	}
}

// CheckServiceHelper measures the native door.
func CheckServiceHelper(ctx context.Context, manager string) ServiceHelperStatus {
	return checkServiceHelper(ctx, defaultHelperChecker(manager))
}

// checkServiceHelper is the testable core.
func checkServiceHelper(ctx context.Context, c helperChecker) ServiceHelperStatus {
	st := ServiceHelperStatus{ApplierPath: c.Applier, UnitPath: c.PathUnit}
	if c.Manager != "" && c.Manager != "systemd" {
		// The applier exists for systemd path units. On docker the door is the socket
		// (B542), on OpenRC the bare-sudoers path, on none there is no service.
		st.Verdict = HelperNotApplicable
		st.Detail = "the privileged applier is a systemd path unit; this host is " + c.Manager
		return st
	}
	st.PanelDir = filepath.Clean(c.PanelDir())
	if _, err := c.ReadFile(c.Applier); err != nil {
		st.Verdict = HelperApplierMissing
		st.Detail = fmt.Sprintf("%s: %v", c.Applier, err)
		return st
	}
	unit, err := c.ReadFile(c.PathUnit)
	if err != nil {
		st.Verdict = HelperUnitMissing
		st.Detail = fmt.Sprintf("%s: %v", c.PathUnit, err)
		return st
	}
	st.WatchedDir = unitWatchedDir(string(unit))
	if st.WatchedDir == "" {
		st.Verdict = HelperDirMismatch
		st.Detail = "the path unit declares no PathExists= on service.request.props"
		return st
	}
	// systemd units always carry POSIX paths, whoever is asking: compare in that space
	// (filepath.ToSlash makes the Windows test run coherent without changing Linux).
	watched := path.Clean(filepath.ToSlash(st.WatchedDir))
	panel := path.Clean(filepath.ToSlash(st.PanelDir))
	if watched != panel {
		// The request would be written where nobody watches.
		st.Verdict = HelperDirMismatch
		st.Detail = fmt.Sprintf("the unit watches %s, the panel writes to %s", st.WatchedDir, st.PanelDir)
		return st
	}
	enabled, active := c.UnitState(ctx, filepath.Base(c.PathUnit))
	if !enabled || !active {
		st.Verdict = HelperUnitInactive
		st.Detail = fmt.Sprintf("skygate-service.path enabled=%t active=%t — the request would be staged and never fired", enabled, active)
		return st
	}
	st.Verdict = HelperOK
	return st
}

// unitWatchedDir parses the DIRECTORY part of a systemd `.path` unit's PathExists=.
// Pure, so the mistyped/dir-mismatched cases are testable without a systemd host.
func unitWatchedDir(unit string) string {
	for _, raw := range strings.Split(unit, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "PathExists=") {
			continue
		}
		p := strings.TrimSpace(strings.TrimPrefix(line, "PathExists="))
		if p == "" {
			return ""
		}
		return path.Dir(p)
	}
	return ""
}
