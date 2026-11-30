// headscale_page_render_b543_test.go — B543 (2026-11-30).
//
// The two things the operator asked to SEE are page behaviour: which piece of the native
// no-sudo door is missing, and that the running version changed (possibly not through
// skygate). Both are pinned by executing the real template with real view models.
package handlers

import (
	"bytes"
	"strings"
	"testing"

	"skygate/internal/feature/admin"
	"skygate/internal/headscale"
)

// TestB543_BrokenNativeDoorNamesTheMissingPiece — a path unit that exists but does not
// fire must not read as «помощник не установлен»; the page names the piece.
func TestB543_BrokenNativeDoorNamesTheMissingPiece(t *testing.T) {
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: headscale.ServiceRunning, APIOK: true,
		APIURL: "http://127.0.0.1:50444",
	}
	svc.RestartMode = headscale.RestartViaInstall
	svc.RestartBlock = "headscale_service.restart_blocked_helper"
	svc.HelperVerdict = string(headscale.HelperUnitInactive)
	svc.HelperVerdictKey = "headscale_service.helper_verdict_unit_inactive"
	svc.HelperDetail = "skygate-service.path enabled=true active=false — the request would be staged and never fired"
	svc.InstallKey = "headscale_service.install_helper_manual"
	svc.ManualInstallCmd = "sudo bash deploy/install-service-helper.sh"

	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", headscaleRenderData(svc)); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "headscale_service.helper_verdict_unit_inactive") {
		t.Error("the page does not name WHICH piece of the native door is missing")
	}
	if !strings.Contains(got, "active=false") {
		t.Error("the measured evidence is not shown — the operator cannot tell a stopped unit from a missing one")
	}
	if !strings.Contains(got, "sudo bash deploy/install-service-helper.sh") {
		t.Error("the one-time command is missing")
	}
}

// TestB543_VersionChangeIsVisible — «обновление прошло не от skygate» must be a line on the
// page, with both versions.
func TestB543_VersionChangeIsVisible(t *testing.T) {
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{Manager: "systemd", State: headscale.ServiceRunning, APIOK: true}
	data := headscaleRenderData(svc)
	data["MonitorOK"] = true
	data["VersionChanged"] = true
	data["VersionChangeText"] = "Обнаружено изменение версии headscale: 0.29.6 → 0.29.7"

	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", data); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "0.29.6 → 0.29.7") {
		t.Error("the observed version change is not rendered — an out-of-band upgrade would stay invisible")
	}
}
