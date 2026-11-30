// headscale_page_render_b542_test.go — B542 (2026-11-29).
//
// The restart ladder and the install button are PAGE behaviour, so they are pinned by
// executing the real template with real view models (the B539/B541 harness). A Go-only
// test would stay green while the page kept saying «кнопка недоступна» on a docker
// install where the socket — and therefore the restart — is right there.
package handlers

import (
	"bytes"
	"strings"
	"testing"

	"skygate/internal/feature/admin"
	"skygate/internal/headscale"
)

// b542Render renders the real card with the given restart view fields.
func b542Render(t *testing.T, mu func(v *admin.HeadscaleServiceView)) string {
	t.Helper()
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: headscale.ServiceRunning, APIOK: true,
		APIURL: "http://127.0.0.1:50444",
	}
	mu(&svc)
	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", headscaleRenderData(svc)); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// TestB542_DockerInstallShowsTheRestartButton — the operator's actual case: docker, no
// sudo, the socket present. The button must be there and the page must name the door.
func TestB542_DockerInstallShowsTheRestartButton(t *testing.T) {
	got := b542Render(t, func(v *admin.HeadscaleServiceView) {
		v.Facts.Manager = "docker"
		v.Facts.Restart = headscale.RestartCaps{
			Manager: "docker", DockerReachable: true, DockerCLI: true,
			DockerSocket: true, Container: "headscale",
		}
		v.RestartMode = headscale.RestartViaDocker
		v.RestartModeKey = "headscale_service.restart_via_docker"
	})
	if strings.Contains(got, "headscale_service.restart_blocked_helper") {
		t.Error("a docker install with the socket still renders «помощник не установлен» — that is the defect B542 fixes")
	}
	if !strings.Contains(got, `action="/admin/headscale/service/restart"`) {
		t.Error("the restart form is missing although the docker door is open")
	}
	if !strings.Contains(got, "headscale_service.restart_via_docker") {
		t.Error("the page does not name HOW it will restart")
	}
}

// TestB542_RestrictedInstallOffersTheManualCommand — a panel that is neither root nor
// passwordless-sudo must say so and hand over the command, not a dead button.
func TestB542_RestrictedInstallOffersTheManualCommand(t *testing.T) {
	got := b542Render(t, func(v *admin.HeadscaleServiceView) {
		v.RestartMode = headscale.RestartViaInstall
		v.RestartBlock = "headscale_service.restart_blocked_helper"
		v.InstallKey = "headscale_service.install_helper_manual"
		v.CanInstall = false
		v.ManualInstallCmd = "sudo bash deploy/install-service-helper.sh"
	})
	if !strings.Contains(got, "headscale_service.restart_blocked_helper") {
		t.Error("a restricted install does not say the button is unavailable")
	}
	if !strings.Contains(got, "headscale_service.install_helper_manual") {
		t.Error("the page does not explain WHY it cannot install the helper itself")
	}
	if !strings.Contains(got, "sudo bash deploy/install-service-helper.sh") {
		t.Error("the manual command is not shown — «предлагать настроить вручную» is the requirement")
	}
	if strings.Contains(got, `action="/admin/headscale/service/install-helper"`) {
		t.Error("the page offers an install button it cannot honour")
	}
}

// TestB542_PrivilegedInstallOffersTheButton — when the panel CAN install, the button is
// there and posts to the route.
func TestB542_PrivilegedInstallOffersTheButton(t *testing.T) {
	got := b542Render(t, func(v *admin.HeadscaleServiceView) {
		v.RestartMode = headscale.RestartViaInstall
		v.RestartBlock = "headscale_service.restart_blocked_helper"
		v.InstallKey = "headscale_service.install_helper_sudo"
		v.CanInstall = true
		v.ManualInstallCmd = "sudo bash deploy/install-service-helper.sh"
	})
	if !strings.Contains(got, `action="/admin/headscale/service/install-helper"`) {
		t.Error("no install form although CanInstall is true — the whole point of the block")
	}
	if !strings.Contains(got, "headscale_service.install_helper_btn") {
		t.Error("the install button has no label")
	}
}
