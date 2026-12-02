// Headscale route operations: approve-routes (headscale side) and
// SetAdvertisedRoutes (tailscale side, via SSH).
//
// ApproveAllRoutes* runs on the headscale host (so `docker exec
// headscale` is fine). SetAdvertisedRoutes runs on the exit-node
// host, so it shells out over SSH using an explicit `-i <key>` +
// `BatchMode=yes` (never prompt for a password) — the previous
// hard-coded `-F /home/admin/.ssh/config` only worked in the legacy
// /home/admin operator layout; the dockerised skygate container
// has no /home/admin/ at all, so the SSH step silently failed and
// the headscale approve-routes step made the UI look successful
// even though tailscaled on the relay was never re-configured.
//
// The base-route prepending, dedup logic, and AcceptRoutes flag
// fragment live in route_args.go (pure helpers, no I/O, unit-tested
// in route_args_test.go) so the SSH invocation below stays narrowly
// focused on placing the command.
package headscale

import (
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// sshTargetRe is the ONLY shape we accept for exit_servers.ssh_target:
// an optional `user@`, then a hostname / IPv4 literal / bracketed IPv6
// literal, then an optional `:port`. Anchored, no whitespace, no leading
// dash, no shell metacharacters.
//
// B266 (2026-09-19) — see the security note in SetAdvertisedRoutes: the
// value used to be appended positionally to the ssh argv, so a target
// like `-oProxyCommand=…` became an ssh OPTION and executed inside a
// container that holds the docker socket.
var sshTargetRe = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]{1,5})?$`)

// IsSafeSSHTarget reports whether `target` is an acceptable
// exit_servers.ssh_target value. Exported so the /admin/exit-nodes form
// can reject a bad value at write time with a clear message instead of
// failing minutes later inside a background sync.
//
// Pure function (unit-tested).
func IsSafeSSHTarget(target string) bool {
	t := strings.TrimSpace(target)
	if t == "" || len(t) > 255 {
		return false
	}
	if strings.HasPrefix(t, "-") || strings.ContainsAny(t, " \t\n\r;|&$`'\"\\<>(){}*?!") {
		return false
	}
	if !sshTargetRe.MatchString(t) {
		return false
	}
	// A `:port` suffix must be a legal TCP port.
	if i := strings.LastIndex(t, ":"); i >= 0 && !strings.HasSuffix(t, "]") {
		if p, err := strconv.Atoi(t[i+1:]); err != nil || p < 1 || p > 65535 {
			return false
		}
	}
	// A bare IP literal is fine; a hostname must contain at least one
	// letter or dot (rejects things like "123").
	host := t
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	return strings.ContainsAny(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ.")
}

// ApproveAllRoutes enables all pending routes for a node via headscale
// CLI (docker exec). 2026-07-07: previously used /api/v1/routes but
// that's deprecated/http.StatusNotFound in headscale 0.29.1. Now we shell out to
// `docker exec headscale headscale nodes approve-routes -i <id> -r <routes>`.
func (c *Client) ApproveAllRoutes(nodeHostname string) (int, error) {
	return c.ApproveAllRoutesWithList(nodeHostname, nil)
}

// ApproveAllRoutesWithList is ApproveAllRoutes with an explicit route
// list. When routes is nil, the function fetches the node's current
// availableRoutes via the API and uses those. Returns the number of
// routes approved.
func (c *Client) ApproveAllRoutesWithList(nodeHostname string, routes []string) (int, error) {
	nodes, err := c.ListAllNodes()
	if err != nil {
		return 0, err
	}
	var nodeID int
	for _, n := range nodes {
		if strings.EqualFold(n.Hostname, nodeHostname) || strings.EqualFold(n.GivenName, nodeHostname) {
			nodeID, _ = strconv.Atoi(n.ID)
			break
		}
	}
	if nodeID == 0 {
		return 0, fmt.Errorf("node %q not found", nodeHostname)
	}

	return c.approveRoutesForNodeID(nodeID, routes)
}

// approveRoutesForNodeID is the inner worker: takes a node ID
// and a routes list, fetches AvailableRoutes if routes is nil,
// and shells out to the headscale CLI. 2026-07-17: v0.18.1 —
// factored out so the v0.18.1 "Tag as exit-node" button
// can approve just 0.0.0.0/0+::/0 without ApproveAllRoutes'
// "approve every pending route" behaviour (which would
// accidentally approve relay-3's 200+ subnets).
func (c *Client) approveRoutesForNodeID(nodeID int, routes []string) (int, error) {
	if nodeID == 0 {
		return 0, fmt.Errorf("invalid node id 0")
	}

	if len(routes) == 0 {
		var nodeInfo struct {
			Node struct {
				AvailableRoutes []string `json:"availableRoutes"`
			} `json:"node"`
		}
		if err := c.do("GET", fmt.Sprintf("/api/v1/node/%d", nodeID), nil, &nodeInfo); err == nil {
			routes = nodeInfo.Node.AvailableRoutes
		}
	}

	if len(routes) == 0 {
		return 0, nil
	}

	var apiErr error
	// 1. REST API first — it is the only path that works on EVERY install kind
	//    (docker, systemd, binary). headscale has exposed
	//    POST /api/v1/node/{id}/approve_routes since 0.23; the old
	//    /api/v1/routes endpoint is the one that was deprecated, which is why
	//    the CLI fallback was added in 2026-07-07.
	if err := c.do("POST", fmt.Sprintf("/api/v1/node/%d/approve_routes", nodeID),
		map[string]any{"routes": routes}, nil); err == nil {
		return len(routes), nil
	} else {
		apiErr = err
	}

	// 2. CLI fallback, install-kind aware: `docker exec` on a containerised
	//    headscale, the `headscale` binary directly on a NATIVE install.
	//    Pre-2026-09-19 this branch hardcoded docker, so every native install
	//    failed the "Tag as exit-node" / approve-routes flow with
	//    `exec: "docker": executable file not found in $PATH`
	//    (operator report, native Debian host).
	routeStr := strings.Join(routes, ",")
	args := []string{"nodes", "approve-routes", "-i", strconv.Itoa(nodeID), "-r", routeStr, "--force"}
	out, cliErr := c.runHeadscaleCLI(args...)
	if cliErr != nil {
		return 0, fmt.Errorf("approve-routes: API failed (%v) and CLI failed (%w: %s)", apiErr, cliErr, strings.TrimSpace(string(out)))
	}
	return len(routes), nil
}

// runHeadscaleCLI runs a headscale CLI verb on whichever install kind this
// deployment is: `docker exec <container> <binary> …` when docker and a
// container name are available, the local `headscale` binary otherwise
// (systemd/binary installs, where docker is not installed at all).
//
// B332 (2026-10-01): an EMPTY ExecContainer means "there is no container to
// exec into", NOT "use the container literally named `headscale`". The old
// default made the field impossible to disable, and that was not a theoretical
// problem:
//
//   - tags.go, preauth.go and nodes.go all read `ExecContainer == ""` as
//     "the CLI path is not configured" and refuse to run it;
//   - headscale_test.go documented `c.ExecContainer = ""` as "disable CLI
//     fallback" while this function silently used the `headscale` container;
//   - measured on the reference VM, where that container IS running: the
//     "no CLI" premise of TestGetACLAPIFailsNoContainer and
//     TestGetACLNamesEveryRungInTheError_B294 was false, `GetACL()` returned
//     the LIVE policy instead of an error, and both tests failed — reading as
//     a product regression when the product was fine and the test was not
//     hermetic.
//
// New() always sets a non-empty value (HEADSCALE_CONTAINER, default
// `headscale`), so production behaviour is unchanged; only a caller that
// deliberately clears the field is affected, and it now gets what it asked
// for: the local binary, or a clear failure if there is none.
func (c *Client) runHeadscaleCLI(args ...string) ([]byte, error) {
	container := c.ExecContainer
	bin := c.headscaleCLIPath()
	_, lookErr := exec.LookPath("docker")
	dockerUsable := lookErr == nil && container != ""

	// A native install (or a caller that cleared the container): try the local
	// binary first so we do not even attempt a docker lookup that cannot
	// succeed.
	if dockerUsable && c.dockerRunner != nil {
		full := append([]string{"exec", container, bin}, args...)
		return c.dockerRunner(full...)
	}
	if dockerUsable {
		full := append([]string{"exec", container, bin}, args...)
		out, err := exec.Command("docker", full...).CombinedOutput()
		if err == nil {
			return out, nil
		}
		// docker exists but the container/binary layout differs — fall through
		// to the local binary and keep the docker error for the caller.
		local, localErr := exec.Command("headscale", args...).CombinedOutput()
		if localErr == nil {
			return local, nil
		}
		return out, fmt.Errorf("docker exec failed (%v); local headscale failed (%v)", err, localErr)
	}
	out, err := exec.Command("headscale", args...).CombinedOutput()
	if err != nil {
		// B272.6: name the ACTUAL install kind in the hint. The old wording
		// offered docker and "install the headscale CLI" side by side, so a
		// native (systemd) host — where docker is absent by design and the CLI
		// IS installed — got a sentence that fit none of its facts. Live on
		// aro: `docker not in PATH and "headscale" failed: exit status 1 …`
		// while the real cause was the socket permission
		// (`/var/run/headscale/headscale.sock: permission denied`), and the
		// REST path had already succeeded anyway.
		return out, fmt.Errorf("local headscale CLI %q failed: %w — on a native install the CLI needs access to the headscale socket (add the skygate user to the headscale group) and its own config (e.g. -c /etc/headscale/config.yaml); for a containerised headscale set SKYGATE_HEADSCALE_CONTAINER, and for a different CLI path set SKYGATE_HEADSCALE_CLI", "headscale", err)
	}
	return out, nil
}

// headscaleCLIPath is the in-container path of the headscale binary (the
// official image ships /ko-app/headscale; SKYGATE_HEADSCALE_CLI overrides it
// for images with the binary on $PATH).
func (c *Client) headscaleCLIPath() string {
	if p := os.Getenv("SKYGATE_HEADSCALE_CLI"); p != "" {
		return p
	}
	return "/ko-app/headscale"
}

// splitSSHTarget parses an `user@host:port` SSH target into the
// (host, port) pair that `ssh` expects on the command line.
// Returns the original target as `host` when there's no port
// suffix. Strips the `user@` prefix so the host can be passed
// directly to `ssh` together with a `-p port` flag (the
// `user@host:port` shorthand is ssh_config-only — `ssh` on
// the command line interprets `:` as part of the hostname
// and tries to resolve it via DNS, which is why a target like
// `root@193.233.130.178:18022` used to fail with "Could not
// resolve hostname 193.233.130.178:18022").
//
// Examples:
//
//	splitSSHTarget("root@193.233.130.178:18022")
//	  -> "root@193.233.130.178", "18022"
//	splitSSHTarget("root@karolina")
//	  -> "root@karolina", ""
//	splitSSHTarget("karolina")
//	  -> "karolina", ""
//	splitSSHTarget("root@[2001:db8::1]:2222")
//	  -> "root@[2001:db8::1]", "2222"
func splitSSHTarget(target string) (host, port string) {
	host = target
	if i := strings.LastIndex(target, ":"); i >= 0 {
		candidate := target[i+1:]
		if _, err := strconv.Atoi(candidate); err == nil {
			port = candidate
			host = target[:i]
		}
	}
	return host, port
}

// ApproveRoutesForNodeID approves a specific route list on
// a headscale node identified by numeric ID. 2026-07-17:
// v0.18.1 — public API for the "Tag as exit-node" button
// on /admin/exit-nodes. The button approves only the
// exit-node bases (0.0.0.0/0, ::/0) instead of the full
// availableRoutes set (relay-3 has 200+ subnets that the
// operator does NOT want auto-approved).
//
// Routes that are not in the node's AvailableRoutes will
// fail the headscale CLI with a clear error — callers
// should first verify the routes are advertised (read the
// node via API and check AvailableRoutes).
func (c *Client) ApproveRoutesForNodeID(nodeID int64, routes []string) (int, error) {
	return c.approveRoutesForNodeID(int(nodeID), routes)
}

// SetAdvertisedRoutes updates advertised routes on an exit node via SSH.
//
// acceptRoutes controls whether --accept-routes is also re-applied on the
// node:
//
//	-1 -> --accept-routes=false (recommended for nodes that co-host another
//	                           VPN server, e.g. Amnezia-AWG on relay-3;
//	                           without this, Tailscale pulls Google/Telegram
//	                           subnets from peers into source-routing table
//	                           52 and traffic from the other VPN black-holes)
//	 0 -> do not touch AcceptRoutes (legacy behaviour, default for nodes
//	      that do not opt in via exit_servers.accept_routes)
//	 1 -> --accept-routes=true  (full legacy behaviour, OK for pure
//	                             exit-nodes that share no other VPN)
//
// sshTarget is the SSH target in `user@host[:port]` form (typically the
// value of exit_servers.ssh_target). When empty, the function falls back
// to `nodeHostname` — the historical behaviour, which only works for
// hosts whose Tailscale name resolves directly in DNS / /etc/hosts.
//
// sshKeyPath is the absolute path to the private key INSIDE the
// skygate container (typically the value of exit_servers.ssh_key_path,
// or the Config.SSHKeyPath / SKYGATE_EXIT_SSH_KEY default). When
// empty, the function refuses to run and returns a clear error
// rather than falling back to the legacy /home/admin/.ssh/config
// path (which doesn't exist in the container) — silently falling
// back to a non-existent path is what bit us pre-v0.33.1.
//
// 2026-08-04 v0.33.1: signature changed. The previous single-arg
// `SetAdvertisedRoutes(node, routes, acceptRoutes)` hard-coded
// `/home/admin/.ssh/config` and always SSH'd to `nodeHostname`.
// The hard-coded config file doesn't exist in the dockerised
// skygate; the per-exit-node `ssh_target` (which encodes the
// non-default `Port 18022` karolina uses) was being ignored.
// Callers MUST pass both sshTarget and sshKeyPath now.
//
// The optional trailing `jump` is a PEER relay to reach `sshTarget` THROUGH
// (`ssh -J`, B353): when the portal's own network has no route to a relay — a
// blocked DERP region or a geo-blocked address — another relay that is on the
// same tailnet usually has one, and one extra hop restores management instead
// of leaving the relay permanently unconfigurable. Empty means a direct
// connection, which is what every pre-B353 caller gets.
// B547 (2026-12-01): SetAdvertisedRoutes keeps its shape for every caller that has no
// verdict to offer; the monitor's CONFIRMED IPv6 verdict is passed through the
// ...WithVerdict form by the exit-node sync.
func (c *Client) SetAdvertisedRoutes(nodeHostname string, routes []string, acceptRoutes int, sshTarget, sshKeyPath string, jump ...string) (string, error) {
	return c.SetAdvertisedRoutesWithVerdict(nodeHostname, routes, acceptRoutes, sshTarget, sshKeyPath, false, jump...)
}

// SetAdvertisedRoutesWithVerdict is SetAdvertisedRoutes with one extra input: whether the
// exit-node monitor has CONFIRMED (two consecutive probes, B546) that this relay cannot
// carry IPv6.
//
// WHY THE SOFT PROBE IS NOT ENOUGH. `probeRelayUplink` answers «does the host have a
// global v6 address and a default route» — the host-level question B538 needed. It cannot
// see a broken PATH: emilia has both, and its provider drops every packet above the
// 1456-byte path MTU, so the v6 default it advertises black-holes every client's IPv6
// (measured: a ~2-minute window in which every TLS dial failed). Withholding `::/0` from
// such a relay makes v6-first apps (Meta/Instagram on a phone) fall back to IPv4 instead
// of dying inside the tunnel — the exact symptom the operator reported.
func (c *Client) SetAdvertisedRoutesWithVerdict(nodeHostname string, routes []string, acceptRoutes int, sshTarget, sshKeyPath string, withholdV6 bool, jump ...string) (string, error) {
	if len(routes) == 0 {
		return "", fmt.Errorf("empty routes list")
	}
	// Build the SSH target. The exit_servers.ssh_target column was
	// added in v0.24 precisely so each relay can live on a non-default
	// port + have its own user (root / a dedicated deploy user); using
	// nodeHostname as the SSH target is a fallback for nodes that
	// haven't been customised through the /admin/exit-nodes form.
	target := strings.TrimSpace(sshTarget)
	// targetSource records WHY the target is what it is, so a failed ssh can
	// say it (B292): "Could not resolve hostname <node>" is the signature of
	// this fallback, and pre-B292 nothing anywhere told the operator that
	// exit_servers had neither ssh_target nor tailscale_ip — while
	// /admin/exit-nodes displayed the relay's Tailscale IP read from
	// headscale. The page and the sync disagreed with no way to see it.
	targetSource := "exit_servers.ssh_target"
	if target == "" {
		target = nodeHostname
		targetSource = "the node name (exit_servers has neither ssh_target nor tailscale_ip for this relay)"
	}
	// Refuse to run with an empty key path. The legacy fallback
	// (`/home/admin/.ssh/config`) silently failed in the dockerised
	// skygate, and a missing-key error is more honest than a
	// "config file not found" coming out of `ssh` two minutes later.
	// B266 (2026-09-19) — SECURITY: `ssh_target` comes from the
	// operator-writable exit_servers table and used to be appended
	// POSITIONALLY to the ssh argv, so a value beginning with `-`
	// (e.g. `-oProxyCommand=<cmd>`) was parsed by ssh as an OPTION and
	// executed inside the skygate container — which mounts
	// /var/run/docker.sock and carries NET_ADMIN+SYS_ADMIN. That is a
	// container-root escalation reachable by any admin session.
	//
	// Two independent guards now:
	//   1. a strict shape check on the target (user@host[:port] only);
	//   2. `--` before the host plus explicit hardening options, so
	//      even a future validation regression cannot turn the value
	//      into an option.
	if !IsSafeSSHTarget(target) {
		return "", fmt.Errorf("SetAdvertisedRoutes(%s): refusing unsafe ssh_target %q (expected [user@]host[:port])", nodeHostname, target)
	}
	// B353: the jump hop comes from the same operator-writable table (another
	// relay's row), so it gets the same shape check before it reaches an argv.
	// `ssh -J <value>` parses its argument as a connection spec, not as options,
	// but an embedded `-o…`/space/newline is still the class this project already
	// paid for once (B266) — validate rather than argue.
	jumpTarget := ""
	if len(jump) > 0 {
		jumpTarget = strings.TrimSpace(jump[0])
		if jumpTarget != "" && !IsSafeSSHTarget(jumpTarget) {
			return "", fmt.Errorf("SetAdvertisedRoutes(%s): refusing unsafe ssh jump hop %q (expected [user@]host[:port])", nodeHostname, jumpTarget)
		}
		// B353: the hop is spelled out as a ProxyCommand (see jumpProxyCommand),
		// which is a shell string — so the key path that goes into it has to be
		// quotable. Refuse loudly instead of silently applying over a direct
		// connection the caller asked to avoid. An EMPTY key path is left to the
		// key preflight below, which already names it precisely.
		if jumpTarget != "" && strings.TrimSpace(sshKeyPath) != "" && !jumpProxyCommandAllowed(sshKeyPath) {
			return "", fmt.Errorf("SetAdvertisedRoutes(%s): refusing the ssh jump hop through %s: the key path %q cannot be quoted into a ProxyCommand (use a path without spaces or shell metacharacters)", nodeHostname, jumpTarget, strings.TrimSpace(sshKeyPath))
		}
	}
	keyPath := strings.TrimSpace(sshKeyPath)
	// B266: a relative key path would be resolved against the
	// container's CWD and is almost always an operator typo; require
	// absolute so the failure mode is a clear message instead of
	// "Permission denied (publickey)".
	//
	// B292: the emptiness and absoluteness checks now live in
	// SSHKeyProblem together with the filesystem probe, so every caller gets the
	// same verdicts AND the same fix hint (see ssh_key.go). sshKeyPathIsAbs is
	// POSIX-aware: the deployments are Linux, and filepath.IsAbs would call the
	// container default `/ssh-sync/id_ed25519` a relative path on Windows.
	if problem := SSHKeyProblem(keyPath); problem != "" {
		return "", fmt.Errorf("SetAdvertisedRoutes(%s): %s — %s", nodeHostname, problem, SSHKeyFixHint(keyPath))
	}
	// B538 (2026-11-28): ASK THE RELAY ABOUT IPv6 BEFORE CHOOSING THE BASE PAIR.
	//
	// The base pair used to be unconditional, so a v4-only relay advertised ::/0,
	// headscale approved it, and every client's IPv6 entered the tunnel and died
	// there (live: `aisha`, Ip6OutNoRoutes 36 627; the phone on 5G lost Instagram
	// while the v4 apps kept working — see route_args.go). The probe rides the SAME
	// ssh argv the apply is about to use (same target, key and jump hop), so its
	// answer describes exactly the host the command lands on.
	//
	// An UNKNOWN answer deliberately keeps the pre-B538 behaviour (advertise ::/0):
	// "we could not ask" must not silently strip a working relay's IPv6 default,
	// while a positive "no" must.
	probeHost, probePort := splitSSHTarget(target)
	uplink, uplinkProblem := probeRelayUplink(keyPath, probeHost, probePort, jumpTarget)
	hasIPv6 := uplink.HasIPv6()
	if withholdV6 {
		// B547: the CONFIRMED verdict (B546: two consecutive monitor probes) outranks the
		// soft address+route answer — that answer is exactly what a relay with a broken
		// path still returns. See SetAdvertisedRoutesWithVerdict for the incident.
		hasIPv6 = false
	}
	switch {
	case withholdV6:
		log.Printf("SetAdvertisedRoutes(%s): the monitor CONFIRMED a broken IPv6 path (two consecutive probes) — advertising 0.0.0.0/0 only, ::/0 withheld so clients fall back to IPv4 instead of black-holing v6-first apps (B547)", nodeHostname)
	case uplinkProblem != "":
		log.Printf("SetAdvertisedRoutes(%s): IPv6-uplink probe failed (%s) — assuming the relay HAS IPv6 and advertising ::/0 as before (B538)", nodeHostname, uplinkProblem)
	case uplink == UplinkNo:
		log.Printf("SetAdvertisedRoutes(%s): relay reports NO IPv6 uplink — advertising 0.0.0.0/0 only, ::/0 withheld (B538: a v6 default from a v4-only relay black-holes every client's IPv6)", nodeHostname)
	}
	// Always keep 0.0.0.0/0 and ::/0 advertised so the node stays a usable
	// exit node. `tailscale set --advertise-routes=` replaces the list, so
	// any call without these bases would silently strip the exit-node
	// capability. Dedupe to avoid duplicate-route errors on tailscaled.
	// Base routes + dedup + AcceptRoutes flag fragment are pure helpers
	// (see route_args.go) so the SSH invocation below stays narrowly
	// focused on actually placing the command. Any future change to the
	// tailscale flag set belongs in the helper, not here.
	cmd := BuildTailscaleSetCommand(routes, acceptRoutes, hasIPv6)
	// BatchMode=yes: never prompt for a password / passphrase. The
	// skygate process runs headless in a container — an interactive
	// prompt would hang the entire sync goroutine until docker
	// times it out. StrictHostKeyChecking=accept-new: pin the
	// host key on first connect (so a re-deploy to a different
	// relay IP doesn't get silently MITM'd), but don't fail
	// when the host key is new. ConnectTimeout=10: bound the
	// per-call latency so a dead relay doesn't block the whole
	// sync (the operator sees "ssh=err=..." instead of a hung
	// request).
	//
	// sshTarget supports the `user@host:port` shorthand (the
	// natural shape when reading exit_servers.ssh_target from
	// the operator-side /admin/exit-nodes form). `ssh` itself
	// does NOT understand the `host:port` part on the command
	// line (that's an ssh_config-only syntax), so we split the
	// target into (user@host, port) and use `-p port` explicitly.
	// When the target has no `:port` suffix, port stays "" and
	// ssh uses 22.
	host, port := splitSSHTarget(target)
	sshArgs := buildSetAdvertisedRoutesArgv(keyPath, host, port, cmd, jumpTarget)
	sshCmd := exec.Command("ssh", sshArgs...)
	out, err := sshCmd.CombinedOutput()
	if err == nil {
		// B451: THE APPLY IS NOT EVIDENCE UNTIL THE NODE SAYS SO.
		//
		// `tailscale set --advertise-routes=…` returning 0 over SSH is a statement about the ssh
		// command, not about the node: on the reference install emilia's apply reported
		// `relay_apply_state = ok` on every pass while headscale kept showing her advertising two
		// routes out of 137, so «проблемные префиксы» could not be cleared by any panel action —
		// every action took this "successful" path. The same transport now reads the node's own
		// preferences and compares them with what was requested; a mismatch fails the apply with
		// BOTH sides named, which is what turns `ok` into a reason the operator can act on.
		if verr := verifyRoutesOnNode(keyPath, host, port, jumpTarget, nodeHostname, routes, acceptRoutes, hasIPv6); verr != nil {
			return "", verr
		}
		return strings.TrimSpace(string(out)), nil
	}
	// B292: name where the target came from. "Could not resolve hostname <node>"
	// is meaningless without knowing that no ssh_target and no tailscale_ip were
	// configured, and that /admin/exit-nodes showed an IP from headscale.
	// B353: a hop that failed must appear here too — "ssh … Operation timed out"
	// through a peer relay and the same message straight from the portal have
	// completely different fixes.
	through := ""
	if jumpTarget != "" {
		through = " through " + jumpTarget
	}
	return "", fmt.Errorf("ssh %s%s (target from %s, key %s): %s",
		target, through, targetSource, keyPath, strings.TrimSpace(string(out)))
}

// buildSetAdvertisedRoutesArgv composes the ssh argv for one relay application —
// the ONE place that decides which options a route application carries.
//
// Pure (unit-tested). Two properties are deliberate and pinned by contracts:
//
//   - B266 (security): a DIRECT connection always carries `-o ProxyCommand=none`,
//     plus `-o IdentitiesOnly=yes` and `--` before the host, so neither the
//     operator's ssh_config nor a validation regression can turn the target value
//     into an option or a command.
//   - B353: a connection THROUGH a peer relay carries an EXPLICIT
//     `-o ProxyCommand=ssh -W '[%h]:%p' …` instead — see jumpProxyCommand for why
//     the obvious `-J` form cannot be used, and why the hop value is validated by
//     IsSafeSSHTarget in the caller before it arrives here.
func buildSetAdvertisedRoutesArgv(keyPath, host, port, cmd, jumpTarget string) []string {
	args := []string{
		"-i", keyPath,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=10",
	}
	if jump := strings.TrimSpace(jumpTarget); jump != "" {
		args = append(args, "-o", "ProxyCommand="+jumpProxyCommand(keyPath, jump, host, port))
	} else {
		args = append(args, "-o", "ProxyCommand=none")
	}
	args = append(args, "-o", "IdentitiesOnly=yes")
	if port != "" {
		args = append(args, "-p", port)
	}
	// B266: `--` terminates option parsing, so the host is always the first
	// non-option argument even if validation above regresses.
	args = append(args, "--", host, cmd)
	return args
}

// jumpProxyCommand renders the tunnel through a peer relay (B353).
//
// WHY NOT `-J`. The obvious form is `ssh -J <hop> <target>`, and it does not work
// from the skygate container — measured live on the reference deployment,
// OpenSSH 10.3p1:
//
//	ssh -i /ssh-sync/skygate_sync -o BatchMode=yes -o StrictHostKeyChecking=accept-new \
//	    -J root@100.64.0.2:18022 -- root@100.64.0.3 hostname
//	  → root@100.64.0.2: Permission denied (publickey,password).
//
// OpenSSH builds the implicit jump connection as
// `ssh -l <user> -W '[%h]:%p' <hop>`: it inherits neither the identity (`-i`) nor
// the host-key policy, so the hop is asked for a password the container does not
// have, and a hop whose key is not already in known_hosts fails with
// `Host key verification failed` even when the outer command says
// `StrictHostKeyChecking=accept-new`. Spelling the hop out as a ProxyCommand fixes
// both (verified on the same deployment: the same command with
// `-o ProxyCommand=ssh -W '[%h]:%p' -i <key> … -p 18022 -- root@100.64.0.2`
// answers with the target's hostname).
//
// `%h`/`%p` are ssh's own expansions of the TARGET the outer command was given, so
// the tunnel always points at the relay this application is for. The hop string
// comes from `exit_servers` (validated by IsSafeSSHTarget) and the key path is
// checked to be quotable by jumpProxyCommandAllowed, because this value is a shell
// string by definition — ssh runs it with `sh -c`.
func jumpProxyCommand(keyPath, hopTarget, destHost, destPort string) string {
	hopHost, hopPort := splitSSHTarget(strings.TrimSpace(hopTarget))
	parts := []string{
		"ssh", "-W", "'" + ForwardSpec(destHost, destPort) + "'",
		"-i", keyPath,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=10",
		"-o", "IdentitiesOnly=yes",
	}
	if hopPort != "" {
		parts = append(parts, "-p", hopPort)
	}
	parts = append(parts, "--", hopHost)
	return strings.Join(parts, " ")
}

// ForwardSpec renders the `-W <host>:<port>` token ssh expects, bracketing an
// IPv6 literal EXACTLY ONCE (B370).
//
// WHY THIS IS NOT `'[%h]:%p' ANY MORE. ssh expands `%h` to the target AS TYPED on
// the outer command line, and an IPv6 target must be typed bracketed
// (`root@[fd7a:115c:a1e0::2]`) or ssh cannot tell the address from the port — so
// `-[%h]:%p` rendered `[[fd7a:115c:a1e0::2]]:18022` and ssh refused it:
//
//	exit-node sync(karolina): tailnet-jump [fd7a:115c:a1e0::2]:18022 via
//	root@100.64.0.3 … Bad stdio forwarding specification '[[fd7a:115c:a1e0::2]]:18022'
//
// Measured live on the reference deployment 2026-10-09: the jump rung that
// reaches an IPv6-only relay was dead, so a relay whose Tailscale IPs are
// IPv6-first lost one rung of the ladder. The spec is now built from the SAME
// host/port the outer ssh is given (the caller passes both), which keeps the
// original property — the tunnel always points at the relay this application is
// for — and makes the bracketing deterministic.
//
// IPv4 and hostnames are NOT bracketed: `ssh -W host:port` is the documented
// form, and it is what the live IPv4 jumps always carried once ssh had stripped
// the brackets `%h` supplied.
func ForwardSpec(host, port string) string {
	h := strings.TrimSpace(host)
	// The caller passes the same `[user@]host` string the outer ssh receives, so
	// the user (if any) must be dropped here: `-W` takes a HOST, and `user@host`
	// is not a hostname. An IPv6 literal cannot contain '@', so the last '@' is
	// always the user separator.
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if strings.Contains(h, ":") {
		// An IPv6 literal (the caller splits a port off before this).
		h = "[" + h + "]"
	}
	p := strings.TrimSpace(port)
	if p == "" {
		p = "22"
	}
	return h + ":" + p
}

// jumpProxyCommandAllowed reports whether the key path can be embedded in the
// ProxyCommand shell string. A path with whitespace or a shell metacharacter would
// change the command's meaning, and quoting it correctly is not worth the risk:
// SetAdvertisedRoutes REFUSES such a jump (with a named reason) rather than quietly
// falling back to a direct connection the caller asked it to avoid.
//
// Pure (unit-tested).
func jumpProxyCommandAllowed(keyPath string) bool {
	p := strings.TrimSpace(keyPath)
	if p == "" {
		return false
	}
	return !strings.ContainsAny(p, " \t\n\r\"'`$\\;|&<>()*?!#~{}[]")
}
