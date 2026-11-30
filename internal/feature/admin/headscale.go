package admin

// headscale.go — /admin/headscale page.
//
// Two subjects share this page on purpose: WHAT VERSION headscale should be (the
// headscale-update-monitor, v0.20.0) and WHAT THE SERVICE IS DOING right now
// (B533, 2026-11-27). The operator who lands here because "headscale is broken"
// needs both — and B533 exists because on 2026-11-27 neither answer was given:
// the service was healthy, the host had been moved to a new IPv4 and the zone
// still named the old one.
//
// Handlers: GetAdminHeadscale, PostAdminHeadscaleCheckNow,
// PostAdminHeadscaleServiceRestart.
//
// refactor-v0.30 Phase B step 3a: moved from internal/handlers/admin_headscale.go.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"skygate/internal/headscale"
	"skygate/internal/headscale_version"
	"skygate/internal/i18n"
	"skygate/internal/localtime"
)

// headscaleServiceView is the B533 card, pre-formatted for the template.
type headscaleServiceView struct {
	Facts        headscale.ServiceFacts
	StateKey     string // i18n key for the verdict
	BadgeClass   string // "green" / "warning" / "red" / "gray"
	HelperArmed  bool
	LastResult   headscale.ServiceApplyResult
	RestartBlock string // i18n key explaining why the button is disabled ("" = enabled)
	// B542 — WHICH door this install uses, and what is missing when none exists.
	RestartMode      headscale.RestartMode
	RestartModeKey   string // i18n key: "restart_via_helper" | "restart_via_docker" | "restart_via_direct" ("" = no door)
	InstallKey       string // i18n key: "install_helper_root" | "install_helper_sudo" | "install_helper_manual"
	CanInstall       bool   // the panel itself may run the bundled installer
	ManualInstallCmd string // the line the operator can paste when it cannot
	// B543 — WHAT the verified native door is missing, when a piece of it is.
	HelperVerdict    string // "ok" | "applier_missing" | "unit_missing" | "unit_inactive" | "dir_mismatch" | "not_applicable"
	HelperVerdictKey string // i18n key for the verdict ("" = nothing to say)
	HelperDetail     string // the measured evidence (paths, enabled/active flags)
	// B535: is a restart still waiting for the privileged applier, and does the last
	// verdict actually describe the service this page just measured.
	Pending     headscale.ServicePending
	PostRestart headscale.PostRestart
	// B539: the post-restart verdict RESOLVED TO TEXT. It used to be a page-data key,
	// but the template reads it INSIDE {{with .Service}}, where `.` is this struct — so
	// the lookup failed and the whole page rendered as an error string (the operator's
	// screenshot). Display-ready text belongs here with StateKey/RestartBlock.
	PostRestartText string
	// B429: times are formatted in the INSTALL's zone and handed to the template as
	// strings. A template that calls .Format itself renders in the server's zone,
	// which is how the operator got «05:12» for an 08:12 Moscow release.
	MeasuredAtText  string
	PendingSinceTxt string
}

// HeadscaleServiceView is headscaleServiceView under an exported name, so the rendering layer can
// EXECUTE this card with a real view value.
//
// B539 (2026-11-29) — WHY THE ALIAS EXISTS. The card lives inside `{{with .Service}}`, where `.` is
// this struct, and an unexported type cannot be constructed by `internal/handlers` — so no test
// could run the template against the real model, and the page shipped with `.PostRestartText` read
// from PAGE DATA while the dot pointed at this struct: the whole layout died with
//
//	can't evaluate field PostRestartText in type admin.headscaleServiceView
//
// `internal/handlers/headscale_page_render_b539_test.go` now executes the real template with this
// value, which is the same guard B448 shipped for `/admin/derp/relays` (it exports `DerpRelayRows`
// for the same reason). A type alias, not a wrapper: the render test must see the REAL field set,
// because a wrapper would let the two drift apart again.
type HeadscaleServiceView = headscaleServiceView

// buildHeadscaleServiceView measures the service. Bounded: the whole collection
// (manager commands, DNS, a 2.5 s API probe, the B272 policy audit) runs under one
// deadline, because this page is exactly the one an operator opens WHILE
// headscale is down.
func (s *Service) buildHeadscaleServiceView() headscaleServiceView {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	var client *headscale.Client
	if s.HSGlobalFn != nil {
		client = s.HSGlobalFn()
	}
	facts := client.CollectServiceFacts(ctx, headscale.ServiceProbe{})

	v := headscaleServiceView{
		Facts:       facts,
		StateKey:    "headscale_service.state_" + string(facts.State),
		HelperArmed: headscale.ServiceHelperArmed(),
	}
	switch {
	case facts.State.Healthy():
		v.BadgeClass = "green"
	case facts.State == headscale.ServiceRunningAPIDown, facts.State == headscale.ServiceStopped:
		v.BadgeClass = "warning"
	case facts.State == headscale.ServiceAbsent, facts.State == headscale.ServiceUnknown:
		v.BadgeClass = "gray"
	default:
		v.BadgeClass = "red"
	}
	if res, err := headscale.ReadServiceApplyResult(); err == nil {
		v.LastResult = res
	}
	// B535: «нажал и ничего» is a state of its own — the request file exists until
	// the applier consumes it, and the verdict only describes the service when it is
	// OLDER than this measurement.
	v.Pending = headscale.ReadServicePending()
	v.PostRestart = headscale.PostRestartVerdict(facts, v.LastResult)
	v.MeasuredAtText = localtime.FormatSeconds(facts.MeasuredAt)
	if v.Pending.Present && !v.Pending.Since.IsZero() {
		v.PendingSinceTxt = localtime.FormatSeconds(v.Pending.Since)
	}
	// B542: the restart button is enabled only for a door this install really has,
	// and the page names that door. Before this block the only door was the
	// root-owned applier, so every docker install (where sudo does not exist and
	// the socket IS mounted) read «кнопка недоступна».
	v.RestartMode = facts.Restart.Mode()
	switch v.RestartMode {
	case headscale.RestartViaHelper:
		v.RestartModeKey = "headscale_service.restart_via_helper"
	case headscale.RestartViaDocker:
		v.RestartModeKey = "headscale_service.restart_via_docker"
	case headscale.RestartViaDirect:
		v.RestartModeKey = "headscale_service.restart_via_direct"
	}
	v.RestartBlock = facts.Restart.BlockedKey()
	v.InstallKey = facts.Restart.InstallKey()
	v.CanInstall = facts.Restart.InstallableFromPage()
	v.ManualInstallCmd = manualInstallCommand(facts.Restart)
	// B543: the native door is VERIFIED, not assumed — and when a piece is missing the
	// page names that piece instead of repeating «помощник не установлен» for a door
	// whose files exist but whose unit never fires.
	v.HelperVerdict = string(facts.Restart.HelperStatus.Verdict)
	v.HelperDetail = facts.Restart.HelperStatus.Detail
	if v.HelperVerdict != "" && v.HelperVerdict != string(headscale.HelperOK) &&
		v.HelperVerdict != string(headscale.HelperNotApplicable) {
		v.HelperVerdictKey = "headscale_service.helper_verdict_" + v.HelperVerdict
	}
	return v
}

// manualInstallCommand is the exact line the operator can paste when the panel
// cannot install the helper itself — or the restart command when the install kind
// has no helper at all (docker, where the door is the socket).
func manualInstallCommand(caps headscale.RestartCaps) string {
	if caps.Mode() == headscale.RestartViaDocker {
		return ""
	}
	if caps.Manager == "docker" {
		container := caps.Container
		if container == "" {
			container = "headscale"
		}
		return "docker compose restart " + container + "   # or: docker restart " + container
	}
	return "sudo bash deploy/install-service-helper.sh"
}

// GetAdminHeadscale renders /admin/headscale. Admin-only.
func (s *Service) GetAdminHeadscale(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	var (
		latest      headscale_version.Release
		update, brk bool
		checkedAt   time.Time
		history     []headscale_version.HeadscaleReleaseRecord
		pinned      string
		monitorOK   bool
		// B297: what the RUNNING headscale answered, next to what the operator
		// declared. Without both, a stale pin is invisible on the one page that
		// exists to compare versions.
		version headscale_version.ServerVersionStatus
	)
	if s.HeadscaleUpdateMonitor != nil {
		latest, update, brk, checkedAt, history, pinned = s.HeadscaleUpdateMonitor.Snapshot()
		version = s.HeadscaleUpdateMonitor.VersionStatus()
		monitorOK = true
	}

	lang := s.I18n.LangFromRequest(r)
	var stateKey string
	switch {
	case !monitorOK:
		stateKey = "headscale_admin.state_disabled"
	case pinned == "":
		stateKey = "headscale_admin.state_no_pin"
	case update && brk:
		stateKey = "headscale_admin.state_breaking"
	case update:
		stateKey = "headscale_admin.state_update"
	default:
		stateKey = "headscale_admin.state_current"
	}

	// B533: what the SERVICE is doing, what its name points at, and what to do
	// about it. Nil-safe on HSGlobalFn (the card then reports the local service
	// only and says so in CollectNotes).
	svc := s.buildHeadscaleServiceView()
	// B535: the ordered verdict is resolved to text HERE, so the template never has
	// to compare a typed string constant (a comparison Go's template engine would
	// have to type-switch on).
	// B539: resolved ON the view (the template reads it inside a context whose `.` is
	// the view), with the request's language — the same rule the card's other text
	// fields follow.
	svc.PostRestartText = ""
	if svc.PostRestart != headscale.PostRestartNone {
		svc.PostRestartText = i18n.T(lang, "headscale_service.post_restart_"+string(svc.PostRestart))
	}

	// Flash values: the B533 codes are translated; everything else is passed
	// through exactly as before (existing links use raw codes like "checked").
	flashOK := r.URL.Query().Get("ok")
	switch flashOK {
	case "service_restart_queued":
		flashOK = i18n.T(lang, "headscale_service.flash_queued")
	case "service_restarted_docker":
		flashOK = i18n.T(lang, "headscale_service.restarted_docker")
	case "service_restarted_direct":
		flashOK = i18n.T(lang, "headscale_service.restarted_direct")
	case "service_helper_installed":
		flashOK = i18n.T(lang, "headscale_service.install_helper_ok")
	}
	flashErr := r.URL.Query().Get("err")
	switch flashErr {
	case "service_helper_missing":
		flashErr = i18n.T(lang, "headscale_service.flash_helper_missing")
	case "service_helper_install_manual":
		flashErr = i18n.T(lang, "headscale_service.install_helper_manual_needed")
	case "service_helper_install_incomplete":
		flashErr = i18n.T(lang, "headscale_service.install_helper_incomplete")
	}

	// B542 — the version DECLARATION and where it came from. The write (when the panel
	// may make it) happens here, because this is the moment an operator is looking at
	// the number that is about to change.
	pinState := s.resolveVersionPin(s.cfgHeadscaleVersionPin(), version.Detected)
	pinSourceKey := ""
	if pinState.Source != "" && pinState.Source != headscale_version.PinSourceNone {
		pinSourceKey = "headscale_admin.version_pin_source_" + string(pinState.Source)
	}
	// B543 — «когда версия изменилась». An upgrade done OUTSIDE skygate (a shell, the OS
	// package manager, another tool) is invisible otherwise: the page shows a number, and a
	// number that never moved looks identical to one that did.
	versionChange := s.trackVersion(version.Detected)
	versionChangeText := ""
	if versionChange.Changed && versionChange.From != "" {
		versionChangeText = fmt.Sprintf(i18n.T(lang, "headscale_admin.version_changed_line"),
			versionChange.From, versionChange.To, versionChange.At)
	}

	s.Backend.RenderWithLayout(w, r, "admin/headscale.html", c, map[string]any{
		"Page":      "admin/headscale",
		"Title":     i18n.T(lang, "title.admin_headscale"),
		"StateKey":  stateKey,
		"StateText": i18n.T(lang, stateKey),
		"MonitorOK": monitorOK,
		"Pinned":    pinned,
		"Version":   version,
		"Latest":    latest,
		"Update":    update,
		"Breaking":  brk,
		"CheckedAt": checkedAt,
		"History":   history,
		"Service":   svc,
		// B542: the declaration the page shows is the RESOLVED one (env → manual → auto),
		// and the source is named, so «откуда это число» never has to be guessed.
		"VersionPin":       pinState.Declared,
		"VersionPinSource": pinSourceKey,
		// B543: the last OBSERVED change of the running version (from → to, when).
		"VersionChanged":    versionChange.Changed,
		"VersionChangeText": versionChangeText,
		"VersionSeenAt":     versionChange.At,
		"VersionSeenDate":   versionChange.Since,
		"FlashSuccess":      flashOK,
		"FlashError":        flashErr,
	})
}

// cfgHeadscaleVersionPin returns the operator's env declaration, which outranks the
// stored one. Read from the service's own config so the page and the boot path cannot
// disagree about which number is the declaration.
func (s *Service) cfgHeadscaleVersionPin() string {
	if s.Cfg == nil {
		return ""
	}
	return s.Cfg.HeadscaleVersionPin
}

// PostAdminHeadscaleCheckNow forces the monitor to re-poll GitHub right now.
// Admin-only.
func (s *Service) PostAdminHeadscaleCheckNow(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.HeadscaleUpdateMonitor == nil {
		http.Redirect(w, r, "/admin/headscale?err=monitor_disabled", http.StatusFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.HeadscaleUpdateMonitor.CheckNow(ctx); err != nil {
		http.Redirect(w, r, "/admin/headscale?err="+strconv.Quote(err.Error()), http.StatusFound)
		return
	}
	http.Redirect(w, r, "/admin/headscale?ok=checked", http.StatusFound)
}

// PostAdminHeadscaleServiceRestart restarts headscale through the door THIS
// install actually has (B533 introduced the first one, B542 the ladder).
//
//   - helper: the request is DATA (an action plus an allow-listed service name);
//     the root-owned applier validates it again and writes its verdict back as a
//     file this page renders on the next load. Used on native installs and on any
//     install where the operator installed the helper.
//   - docker: the panel restarts the CONTAINER. No sudo and no helper are
//     involved — docker-compose mounts /var/run/docker.sock for the headscale CLI,
//     and `docker-cli` is in the image, so this is the door a VPS actually has
//     («на VPS и в докере sudo отсутствует»).
//   - direct: the panel process itself is root, so it calls systemctl/rc-service.
//   - anything else: refuse with the measured reason and the command to paste.
//
// The one thing it must never do is pretend: an unsupported door is an audited
// refusal, not a green flash.
func (s *Service) PostAdminHeadscaleServiceRestart(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	v := s.buildHeadscaleServiceView()
	ctx := r.Context()
	switch v.RestartMode {
	case headscale.RestartViaHelper:
		err := headscale.RequestServiceAction("restart", "headscale")
		switch {
		case errors.Is(err, headscale.ErrServiceHelperUnavailable):
			s.Backend.Audit(c.UserID, c.Username, "headscale.restart_refused",
				"privileged service applier is not installed (deploy/install-service-helper.sh)")
			http.Redirect(w, r, "/admin/headscale?err=service_helper_missing", http.StatusFound)
			return
		case err != nil:
			s.Backend.Audit(c.UserID, c.Username, "headscale.restart_refused", err.Error())
			http.Redirect(w, r, "/admin/headscale?err="+url.QueryEscape(err.Error()), http.StatusFound)
			return
		}
		s.Backend.Audit(c.UserID, c.Username, "headscale.restart_queued",
			"request handed to skygate-apply-service.sh (SERVICE=headscale)")
		http.Redirect(w, r, "/admin/headscale?ok=service_restart_queued#service", http.StatusFound)
	case headscale.RestartViaDocker:
		container := v.Facts.Restart.Container
		if err := headscale.RestartContainer(ctx, container); err != nil {
			s.Backend.Audit(c.UserID, c.Username, "headscale.restart_refused", "docker: "+err.Error())
			http.Redirect(w, r, "/admin/headscale?err="+url.QueryEscape(err.Error()), http.StatusFound)
			return
		}
		s.Backend.Audit(c.UserID, c.Username, "headscale.restart_docker",
			"container restarted through the docker door: "+container)
		http.Redirect(w, r, "/admin/headscale?ok=service_restarted_docker#service", http.StatusFound)
	case headscale.RestartViaDirect:
		if err := headscale.RestartLocalService(ctx, v.Facts.Manager, v.Facts.Unit); err != nil {
			s.Backend.Audit(c.UserID, c.Username, "headscale.restart_refused", "direct: "+err.Error())
			http.Redirect(w, r, "/admin/headscale?err="+url.QueryEscape(err.Error()), http.StatusFound)
			return
		}
		s.Backend.Audit(c.UserID, c.Username, "headscale.restart_direct",
			"service restarted by the panel (running as root): "+v.Facts.Unit)
		http.Redirect(w, r, "/admin/headscale?ok=service_restarted_direct#service", http.StatusFound)
	default:
		// No door. Say which one is missing and hand over the command.
		s.Backend.Audit(c.UserID, c.Username, "headscale.restart_refused",
			"no restart door on this install: "+string(v.RestartMode))
		http.Redirect(w, r, "/admin/headscale?err=service_helper_missing#service", http.StatusFound)
	}
}

// PostAdminHeadscaleServiceInstallHelper installs the privileged service helper
// from the page (B542).
//
// Two rungs, both MEASURED and both audited:
//   - the panel is root                      → run the bundled installer;
//   - `sudo -n true` answers (NOPASSWD)      → run it through that sudo;
//   - otherwise                              → refuse, and the page keeps showing
//     the exact command (`sudo bash deploy/install-service-helper.sh`).
//
// It never asks for a password: an operator who has no passwordless sudo gets the
// instruction, not a hanging request.
func (s *Service) PostAdminHeadscaleServiceInstallHelper(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	v := s.buildHeadscaleServiceView()
	caps := v.Facts.Restart
	if !caps.IsRoot {
		if !headscale.ProbePasswordlessSudo(ctx) {
			s.Backend.Audit(c.UserID, c.Username, "headscale.helper_install_refused",
				"the panel is not root and passwordless sudo is not available")
			http.Redirect(w, r, "/admin/headscale?err=service_helper_install_manual#service", http.StatusFound)
			return
		}
		caps.Sudo = true
	}
	res, err := headscale.InstallServiceHelper(ctx, caps)
	if err != nil {
		s.Backend.Audit(c.UserID, c.Username, "headscale.helper_install_failed",
			"method="+res.Method+" err="+err.Error())
		http.Redirect(w, r, "/admin/headscale?err="+url.QueryEscape(err.Error()), http.StatusFound)
		return
	}
	// B543: re-measure the DOOR, not the return code. The installer used to report
	// success from file existence, so a path unit that is present but NOT enabled (or
	// that watches another directory) staged requests nobody ever fired.
	after := headscale.CheckServiceHelper(ctx, v.Facts.Manager)
	s.Backend.Audit(c.UserID, c.Username, "headscale.helper_installed",
		"method="+res.Method+" verdict="+string(after.Verdict)+" detail="+after.Detail)
	if !after.Healthy() {
		http.Redirect(w, r, "/admin/headscale?err=service_helper_install_incomplete#service", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/admin/headscale?ok=service_helper_installed#service", http.StatusFound)
}

// PostAdminHeadscaleServiceCheck measures the service RIGHT NOW and puts the verdict
// in the flash (B535).
//
// The page already measures on every render, so why a button? Because the operator's
// question after a restart is «и что теперь» — and a button is the only way to say
// «это замер, сделанный по моему запросу», with the audit row that goes with it. The
// flash carries the same numbers the card shows, so a green flash cannot disagree
// with a red card.
func (s *Service) PostAdminHeadscaleServiceCheck(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	lang := s.I18n.LangFromRequest(r)
	v := s.buildHeadscaleServiceView()

	api := i18n.T(lang, "headscale_service.api_down")
	if v.Facts.APIOK {
		api = i18n.T(lang, "headscale_service.api_ok")
	}
	msg := fmt.Sprintf(i18n.T(lang, "headscale_service.flash_checked"),
		i18n.T(lang, v.StateKey), api, v.Facts.Journal.Errors, v.Facts.Journal.Warnings)
	s.Backend.Audit(c.UserID, c.Username, "headscale.service_checked", msg)
	http.Redirect(w, r, "/admin/headscale?ok="+url.QueryEscape(msg)+"#service", http.StatusFound)
}
