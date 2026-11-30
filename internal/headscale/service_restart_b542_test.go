// service_restart_b542_test.go — B542 (2026-11-29)
//
// «добавить бы возможность устанавливать сервис перезапуска со страницы как нативно так и в
// докере (зачастую на VPS и в докере sudo отсутствует) если же запущено с ограничением то явно
// выдавать уведомление и предлагать настроить вручную».
//
// Before this block the restart had ONE door — the root-owned applier — so a docker install
// (where sudo does not exist at all and the socket IS mounted for the headscale CLI) read
// «Кнопка недоступна: привилегированный помощник не установлен». These tests pin the ladder:
// which door is used, which one is missing, and that the panel never claims a door it lacks.
package headscale

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestB542_LadderPrefersTheDeliberateDoor(t *testing.T) {
	cases := []struct {
		name string
		caps RestartCaps
		want RestartMode
		// usable + which i18n key the page must show
		usable  bool
		blocked string
		install string
	}{
		{
			name: "native with the applier installed",
			caps: RestartCaps{Manager: "systemd", HelperArmed: true},
			want: RestartViaHelper, usable: true,
		},
		{
			name: "docker with the socket — the door a VPS actually has",
			caps: RestartCaps{Manager: "docker", DockerReachable: true, DockerCLI: true, DockerSocket: true, Container: "headscale"},
			want: RestartViaDocker, usable: true,
		},
		{
			name: "native as root, no applier",
			caps: RestartCaps{Manager: "systemd", IsRoot: true},
			want: RestartViaDirect, usable: true,
		},
		{
			name: "native unprivileged without the applier — installable, not dead",
			caps: RestartCaps{Manager: "systemd"},
			want: RestartViaInstall, blocked: "headscale_service.restart_blocked_helper",
			install: "headscale_service.install_helper_manual",
		},
		{
			name: "docker WITHOUT the socket and without the applier — still nothing to do from here",
			caps: RestartCaps{Manager: "docker", Container: "headscale"},
			want: RestartViaInstall, blocked: "headscale_service.restart_blocked_helper",
			install: "headscale_service.install_helper_manual",
		},
		{
			name: "no local headscale at all",
			caps: RestartCaps{Manager: "none", DockerReachable: true, Container: "headscale"},
			want: RestartNone, blocked: "headscale_service.restart_blocked_absent",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.caps.Mode(); got != c.want {
				t.Fatalf("Mode = %q, want %q", got, c.want)
			}
			if got := c.caps.Usable(); got != c.usable {
				t.Errorf("Usable = %v, want %v", got, c.usable)
			}
			if got := c.caps.BlockedKey(); got != c.blocked {
				t.Errorf("BlockedKey = %q, want %q", got, c.blocked)
			}
			if got := c.caps.InstallKey(); got != c.install {
				t.Errorf("InstallKey = %q, want %q", got, c.install)
			}
		})
	}
}

// TestB542_InstallRungsNameTheDoor — the install action must say WHICH rung it will use.
func TestB542_InstallRungsNameTheDoor(t *testing.T) {
	// A root process on a native host does not INSTALL anything: it has the direct
	// door already (RestartViaDirect), so the page must offer the restart button, not
	// an install button. Installing is only ever the answer when no door exists.
	root := RestartCaps{Manager: "systemd", IsRoot: true}
	if root.InstallableFromPage() || root.InstallKey() != "" {
		t.Errorf("root: InstallableFromPage=%v key=%q — a root process has the direct door, nothing to install", root.InstallableFromPage(), root.InstallKey())
	}
	if root.Mode() != RestartViaDirect || !root.Usable() {
		t.Errorf("root: Mode=%q Usable=%v — the direct door must be open", root.Mode(), root.Usable())
	}
	sudo := RestartCaps{Manager: "systemd", Sudo: true}
	if !sudo.InstallableFromPage() || sudo.InstallKey() != "headscale_service.install_helper_sudo" {
		t.Errorf("sudo: InstallableFromPage=%v key=%q — passwordless sudo is the second rung", sudo.InstallableFromPage(), sudo.InstallKey())
	}
	plain := RestartCaps{Manager: "systemd"}
	if plain.InstallableFromPage() {
		t.Error("a panel that is neither root nor passwordless-sudo must NOT offer the button")
	}
	if plain.InstallKey() != "headscale_service.install_helper_manual" {
		t.Errorf("plain: InstallKey=%q, want the manual rung", plain.InstallKey())
	}
}

// TestB542_DockerRestartGoesThroughTheCLI — the docker door, with the CLI stubbed.
func TestB542_DockerRestartGoesThroughTheCLI(t *testing.T) {
	var got []string
	old := runCommandFn
	runCommandFn = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append([]string{name}, args...)
		return []byte("headscale\n"), nil
	}
	defer func() { runCommandFn = old }()

	if err := RestartContainer(context.Background(), "headscale"); err != nil {
		t.Fatalf("RestartContainer: %v", err)
	}
	want := "docker restart headscale"
	if strings.Join(got, " ") != want {
		t.Fatalf("ran %q, want %q", strings.Join(got, " "), want)
	}
}

// TestB542_DockerRestartRefusesWithoutAContainerName — an empty name must not become
// `docker restart ""` (which would ask the daemon about a nameless container).
func TestB542_DockerRestartRefusesWithoutAContainerName(t *testing.T) {
	err := RestartContainer(context.Background(), "  ")
	if err == nil || !strings.Contains(err.Error(), "container name") {
		t.Fatalf("err = %v, want a refusal naming the missing container", err)
	}
}

// TestB542_InstallerRefusesWithoutAPrivilegedDoor — the panel must never try to install
// behind the operator's back when it cannot.
func TestB542_InstallerRefusesWithoutAPrivilegedDoor(t *testing.T) {
	_, err := InstallServiceHelper(context.Background(), RestartCaps{Manager: "systemd"})
	if err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("err = %v, want a refusal because the panel is neither root nor passwordless sudo", err)
	}
}

// TestB542_InstallerReportsAMissingScript — «run it from the checkout» must be a named
// error, not a silent no-op.
func TestB542_InstallerReportsAMissingScript(t *testing.T) {
	dir := t.TempDir()
	oldWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Skipf("chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	_, err := InstallServiceHelper(context.Background(), RestartCaps{Manager: "systemd", IsRoot: true})
	if !errors.Is(err, ErrInstallerNotFound) {
		t.Fatalf("err = %v, want ErrInstallerNotFound", err)
	}
	if !strings.Contains(err.Error(), "deploy/install-service-helper.sh") {
		t.Errorf("the error does not name the script: %v", err)
	}
}

// TestB542_FindInstallerFindsTheCheckoutLayout pins the search order's first hit.
func TestB542_FindInstallerFindsTheCheckoutLayout(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "deploy", "install-service-helper.sh")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Skipf("chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	got, err := findServiceHelperInstaller()
	if err != nil {
		t.Fatalf("findServiceHelperInstaller: %v", err)
	}
	if got != script {
		t.Fatalf("found %q, want %q", got, script)
	}
}
