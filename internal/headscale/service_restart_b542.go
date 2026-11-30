// service_restart_b542.go — B542 (2026-11-29)
//
// THE RESTART BUTTON MUST KNOW WHAT THIS INSTALL CAN ACTUALLY DO.
//
// Before this block the button had exactly one door: the root-owned
// skygate-service.path applier (B533). On a DOCKER install that door does not
// exist and does not need to — the panel runs in a container beside headscale,
// `docker-cli` is in the image and docker-compose mounts /var/run/docker.sock
// (the same mount the headscale CLI path has used since v1.0) — yet the page said
// «Кнопка недоступна: привилегированный помощник не установлен» and offered
// nothing. On a native install without the helper and without root the honest
// answer is not a dead button either: the page must say WHICH door is missing and
// hand over the command that opens it.
//
// So the ladder is measured, not assumed, and every rung is named:
//
//	helper  — the root-owned applier is installed (works for native AND docker)
//	docker  — docker CLI (or the socket) + the headscale container name
//	direct  — this process is root and the service is local (systemd / OpenRC)
//	install — the helper CAN be installed: root from the page, or passwordless
//	          sudo from the page, or the exact command for the operator
//	none    — headscale is not managed by this host (external control plane)
package headscale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RestartMode is HOW this install can restart the headscale service.
type RestartMode string

const (
	// RestartViaHelper — the privileged applier is installed; the panel drops a
	// data-only request and the root-owned path unit fires it.
	RestartViaHelper RestartMode = "helper"
	// RestartViaDocker — the panel can reach the docker daemon, so it restarts the
	// container directly. No sudo and no helper are involved: this is the normal
	// docker install, where sudo does not exist at all.
	RestartViaDocker RestartMode = "docker"
	// RestartViaDirect — the panel process itself is root and the service is local.
	RestartViaDirect RestartMode = "direct"
	// RestartViaInstall — nothing usable is installed yet, but the helper CAN be
	// installed: from the page when the process (or passwordless sudo) allows it,
	// otherwise with one command the page hands over.
	RestartViaInstall RestartMode = "installable"
	// RestartNone — headscale is not managed by this host; a restart button would
	// promise something nobody can do here.
	RestartNone RestartMode = "none"
)

// RestartCaps is the MEASURED capability set of this install.
type RestartCaps struct {
	HelperArmed bool
	// DockerReachable means a docker client can talk to the daemon: either the CLI
	// is on PATH or the unix socket answers.
	DockerReachable bool
	// DockerCLI is true when the `docker` binary is on PATH (the fast path).
	DockerCLI bool
	// DockerSocket is true when /var/run/docker.sock exists (the API fallback and
	// the real proof that the mount is there).
	DockerSocket bool
	// Container is the headscale container name (`SKYGATE_HEADSCALE_CONTAINER`,
	// default `headscale`), as the CLI path already uses.
	Container string
	// IsRoot is os.Geteuid() == 0.
	IsRoot bool
	// Sudo is true when `sudo -n true` succeeded — passwordless sudo, the only
	// non-interactive door a panel may knock on. Measured on demand, never assumed.
	Sudo bool
	// Manager is the measured manager of the service ("systemd", "openrc",
	// "docker", "none").
	Manager string
	// HelperStatus is the VERIFIED native door (B543): which piece of the
	// applier + path unit chain is missing, when one is. HelperArmed is true only
	// when this verdict is HelperOK.
	HelperStatus ServiceHelperStatus
}

// Mode is the ladder. Order matters: the applier outranks docker (it is the
// deliberate, audited door on a native install), docker outranks direct (a
// container restart is what a docker install wants even if the process happens to
// be root), and "install" is a STATE, not a door.
func (c RestartCaps) Mode() RestartMode {
	if c.Manager == "" || c.Manager == "none" {
		return RestartNone
	}
	if c.HelperArmed {
		return RestartViaHelper
	}
	if c.DockerReachable && c.Container != "" && c.Manager == "docker" {
		return RestartViaDocker
	}
	if c.IsRoot && (c.Manager == "systemd" || c.Manager == "openrc") {
		return RestartViaDirect
	}
	return RestartViaInstall
}

// Usable reports whether the page may enable the restart button.
func (c RestartCaps) Usable() bool {
	switch c.Mode() {
	case RestartViaHelper, RestartViaDocker, RestartViaDirect:
		return true
	}
	return false
}

// BlockedKey is the i18n suffix explaining a disabled button ("" = enabled).
func (c RestartCaps) BlockedKey() string {
	switch c.Mode() {
	case RestartViaHelper, RestartViaDocker, RestartViaDirect:
		return ""
	case RestartNone:
		return "headscale_service.restart_blocked_absent"
	default:
		return "headscale_service.restart_blocked_helper"
	}
}

// InstallKey is the i18n suffix describing how the helper can be installed HERE
// ("" = nothing to install: a door is already open or there is no local service).
func (c RestartCaps) InstallKey() string {
	switch c.Mode() {
	case RestartViaHelper, RestartViaDocker, RestartViaDirect, RestartNone:
		return ""
	case RestartViaInstall:
		// A root process never reaches this state on a native host (it has the direct
		// door), so the only two rungs that can appear here are "passwordless sudo" and
		// "the operator must do it".
		if c.Sudo {
			return "headscale_service.install_helper_sudo"
		}
		return "headscale_service.install_helper_manual"
	}
	return ""
}

// InstallableFromPage reports whether the panel may run the installer itself.
func (c RestartCaps) InstallableFromPage() bool {
	return c.Mode() == RestartViaInstall && (c.IsRoot || c.Sudo)
}

// MeasureRestartCaps collects the capability set. Every field is measured; a
// missing tool is a fact, not an error.
//
// B543: the applier rung is decided by the VERIFIED door (CheckServiceHelper), not by
// "two files exist". A path unit that is present but not enabled — or that watches a
// different directory than the panel writes to — used to count as armed, so the
// operator got a green «запрос отправлен» and nothing happened.
func MeasureRestartCaps(ctx context.Context, manager, container string) RestartCaps {
	help := CheckServiceHelper(ctx, manager)
	caps := RestartCaps{
		HelperArmed:  help.Healthy(),
		HelperStatus: help,
		Container:    strings.TrimSpace(container),
		IsRoot:       os.Geteuid() == 0,
		Manager:      manager,
	}
	if _, err := exec.LookPath(dockerBinary()); err == nil {
		caps.DockerCLI = true
	}
	if _, err := os.Stat(dockerSocketPath()); err == nil {
		caps.DockerSocket = true
	}
	caps.DockerReachable = caps.DockerCLI || caps.DockerSocket
	// Sudo is deliberately NOT probed here: a render must not wait on a sudo
	// timeout, and «can the panel escalate?» is only a question when the operator
	// actually clicks "install". ProbePasswordlessSudo answers it at that moment.
	return caps
}

// dockerSocketPath is overridable so tests never touch the real daemon.
func dockerSocketPath() string {
	if p := os.Getenv("SKYGATE_DOCKER_SOCKET"); p != "" {
		return p
	}
	return "/var/run/docker.sock"
}

// passwordlessSudo is the ONLY non-interactive sudo question a panel may ask:
// `sudo -n true` succeeds when the operator configured NOPASSWD, fails (with a
// password prompt it must not show) otherwise. A failure is not an error — it is
// the measured fact "this panel cannot use sudo".
// ProbePasswordlessSudo measures whether `sudo -n` answers WITHOUT a password.
// Called only from the install action, never from a page render.
func ProbePasswordlessSudo(ctx context.Context) bool {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, sudoBinary(), "-n", "true")
	cmd.Stdin = nil
	return cmd.Run() == nil
}

// --- the docker door -------------------------------------------------------

// RestartContainer restarts the headscale container. Two transports, because a
// minimal host may have one and not the other: the docker CLI (present in the
// skygate image since v0.29.0) and the HTTP API over the unix socket (present
// whenever the socket is mounted and the CLI is not).
func RestartContainer(ctx context.Context, container string) error {
	container = strings.TrimSpace(container)
	if container == "" {
		return errors.New("no headscale container name is configured (SKYGATE_HEADSCALE_CONTAINER)")
	}
	if _, err := exec.LookPath(dockerBinary()); err == nil {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		out, err := dockerRestartCLI(c, container)
		if err == nil {
			return nil
		}
		// Fall through to the socket: "docker: command not found" is already
		// impossible here, but a missing socket/permission is common.
		if apiErr := restartContainerUnixSocket(ctx, container); apiErr == nil {
			return nil
		}
		return fmt.Errorf("docker restart %s: %v: %s", container, err, strings.TrimSpace(string(out)))
	}
	return restartContainerUnixSocket(ctx, container)
}

// restartContainerUnixSocket posts /containers/<name>/restart over the docker
// socket. Deliberately dependency-free: one request, one response code.
func restartContainerUnixSocket(ctx context.Context, container string) error {
	sock := dockerSocketPath()
	if _, err := os.Stat(sock); err != nil {
		return fmt.Errorf("docker socket %s: %w", sock, err)
	}
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(c, http.MethodPost,
		"http://docker/containers/"+container+"/restart?t=10", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("docker socket %s: %w", sock, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("docker socket %s answered %d for container %s", sock, resp.StatusCode, container)
	}
	return nil
}

// --- the direct door (root, native) ----------------------------------------

// RestartLocalService restarts a LOCAL service as root. Used only when the panel
// process itself is root — the applier exists precisely for the normal,
// unprivileged case.
func RestartLocalService(ctx context.Context, manager, unit string) error {
	unit = strings.TrimSpace(unit)
	if unit == "" {
		return errors.New("no service unit name is configured")
	}
	var argv []string
	switch manager {
	case "systemd":
		argv = []string{"systemctl", "restart", unit}
	case "openrc":
		argv = []string{"rc-service", unit, "restart"}
	default:
		return fmt.Errorf("manager %q cannot restart %s directly", manager, unit)
	}
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := runCommand(c, argv[0], argv[1:]...)
	if err != nil {
		return fmt.Errorf("%s: %v: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// --- installing the helper from the page ----------------------------------

// ErrInstallerNotFound means the bundled installer could not be located from
// this process's working directory. Naming every path that was tried is the
// difference between "the panel is broken" and "run it from the checkout".
var ErrInstallerNotFound = errors.New("deploy/install-service-helper.sh was not found next to this binary")

// HelperInstallResult says what the install attempt did, in the operator's terms.
type HelperInstallResult struct {
	// Method is "root" or "sudo" — which door the panel used.
	Method string
	// Arguable says the installer ran and its verdict is trustworthy.
	Armed bool
}

// InstallServiceHelper runs the bundled installer as the page's privileged door.
//
// The panel never escalates silently: it runs the installer only when it IS root
// or when passwordless sudo answers, and the caller audits the attempt either
// way. When neither is true the caller must show MANUAL steps instead.
func InstallServiceHelper(ctx context.Context, caps RestartCaps) (HelperInstallResult, error) {
	// The privilege question is answered BEFORE looking for the script: "I am not
	// allowed to" must never be reported as "the file is missing" — two different
	// operator actions.
	if !caps.IsRoot && !caps.Sudo {
		return HelperInstallResult{}, errors.New("the panel is not root and sudo is not available without a password")
	}
	script, err := findServiceHelperInstaller()
	if err != nil {
		return HelperInstallResult{}, err
	}
	argv := []string{"bash", script}
	method := "root"
	if !caps.IsRoot {
		argv = append([]string{sudoBinary(), "-n"}, argv...)
		method = "sudo"
	}
	c, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		return HelperInstallResult{Method: method}, fmt.Errorf("%s: %v: %s",
			strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
	}
	return HelperInstallResult{Method: method, Armed: ServiceHelperArmed()}, nil
}

// findServiceHelperInstaller looks for the bundled installer in the places a
// release actually puts it: the working directory, next to the executable, and
// one level up from it.
func findServiceHelperInstaller() (string, error) {
	var candidates []string
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "deploy", "install-service-helper.sh"))
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "deploy", "install-service-helper.sh"),
			filepath.Join(filepath.Dir(dir), "deploy", "install-service-helper.sh"),
		)
	}
	candidates = append(candidates, "/app/deploy/install-service-helper.sh")
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w (tried: %s)", ErrInstallerNotFound, strings.Join(candidates, ", "))
}

// --- seams (overridable in tests) ------------------------------------------

// The three package-level seams exist so the ladder can be exercised without a
// docker daemon, a sudoers rule or a systemd host: tests replace them, production
// never does.

var (
	dockerBinaryFn = func() string { return "docker" }
	sudoBinaryFn   = func() string { return "sudo" }
	runCommandFn   = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
)

func dockerBinary() string { return dockerBinaryFn() }
func sudoBinary() string   { return sudoBinaryFn() }

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return runCommandFn(ctx, name, args...)
}

// dockerRestartCLI restarts a container through the CLI. A seam, because the
// production path must run `docker` while a test must not.
func dockerRestartCLI(ctx context.Context, container string) ([]byte, error) {
	return runCommand(ctx, dockerBinary(), "restart", container)
}
