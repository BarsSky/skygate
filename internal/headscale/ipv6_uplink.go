// ipv6_uplink.go — B538 (2026-11-28): DOES THIS RELAY ACTUALLY ROUTE IPv6?
//
// See the long note at the top of route_args.go for the live incident. This file
// owns the one question the advertised base pair depends on, the command that asks
// it, the parser and the two transports (ssh to a remote relay, direct on the
// panel host).
//
// WHY A PROBE AND NOT A COLUMN THE OPERATOR FILLS IN. The capability is a property
// OF THE HOST, and the host is the only place that knows it: `aisha` (HOSTKEY, TR)
// has a single `enp1s0 156.67.63.133/24` and no global v6 address, while `emilia`,
// `karolina` and `sharlotta` all carry a /48. Asking the field a second time is how
// this project has repeatedly produced two answers that disagree; the sync already
// speaks to the relay, so it asks the relay.
package headscale

import (
	"fmt"
	"os/exec"
	"strings"
)

// UplinkVerdict is the tri-state answer of the probe. Unknown is NOT folded into
// No on purpose: "we could not ask" and "the host has no IPv6" have opposite safe
// defaults (see UplinkVerdict.HasIPv6).
type UplinkVerdict int

const (
	// UplinkUnknown — the probe could not be run or its answer was unreadable.
	// Treated as "has IPv6" so a probing failure keeps the pre-B538 behaviour
	// instead of silently stripping a working relay's v6 default.
	UplinkUnknown UplinkVerdict = iota
	// UplinkNo — the relay has no global IPv6 address or no v6 default route.
	UplinkNo
	// UplinkYes — global IPv6 + default route present.
	UplinkYes
)

// String renders the verdict for logs, audits and the admin page.
func (v UplinkVerdict) String() string {
	switch v {
	case UplinkYes:
		return "yes"
	case UplinkNo:
		return "no"
	default:
		return "unknown"
	}
}

// HasIPv6 is the ONLY place the tri-state collapses into a boolean: an unknown
// answer must not change what the relay advertises, a negative must.
func (v UplinkVerdict) HasIPv6() bool { return v != UplinkNo }

// UplinkProbeMarker is the single line the probe prints. Anything else in the
// output is ignored, so a noisy login banner cannot be mistaken for an answer.
const UplinkProbeMarker = "SKYGATE_UPLINK_V6="

// UplinkProbeCommand asks the relay the question, in POSIX sh, over the transport
// the apply already uses. It requires BOTH halves a default route needs:
//
//   - a global (scope global) address that is NOT the tailnet interface — every
//     tailnet node has an fd7a:… ULA on tailscale0, so counting it would answer
//     "yes" on a v4-only host;
//   - a default route in the v6 table — a host can have an address and no
//     upstream, which black-holes exactly the same way.
const UplinkProbeCommand = `sh -c 'if ip -6 route show default 2>/dev/null | grep -q . && ip -6 -br addr show scope global 2>/dev/null | grep -v "^tailscale0" | grep -q .; then echo ` + UplinkProbeMarker + `yes; else echo ` + UplinkProbeMarker + `no; fi'`

// ParseUplinkProbe reads the probe's answer. A missing marker is Unknown: an ssh
// banner, a permission error or an empty read is not a statement about the host.
func ParseUplinkProbe(out string) UplinkVerdict {
	// B544: one parser, two returns — the evidence parser also accepts the older
	// bare `yes`/`no` lines, so a relay probed by the previous release keeps working
	// and a `no reason=…` line is not read as «unknown» (which would re-advertise
	// ::/0 on a relay that just said no).
	return ParseUplinkEvidence(out).Verdict
}

// uplinkProbeRunner is exec-for-probing, injectable so the transport tests do not
// need an ssh server (same pattern as localRunner in local_apply_b293.go).
var uplinkProbeRunner = func(bin string, args ...string) (string, error) {
	out, err := exec.Command(bin, args...).CombinedOutput()
	return string(out), err
}

// probeRelayUplink runs the probe against a REMOTE relay over the same ssh argv
// the apply uses. Returns Unknown with the reason when the transport itself fails.
func probeRelayUplink(keyPath, host, port, jumpTarget string) (UplinkVerdict, string) {
	argv := buildSetAdvertisedRoutesArgv(keyPath, host, port, UplinkProbeCommand, jumpTarget)
	out, err := uplinkProbeRunner("ssh", argv...)
	if err != nil {
		return UplinkUnknown, strings.TrimSpace(firstLine(string(out) + " " + err.Error()))
	}
	return ParseUplinkProbe(out), ""
}

// probeLocalUplink asks THIS host — the B293 case where the exit node and the
// panel live on the same machine.
func probeLocalUplink() (UplinkVerdict, string) {
	out, err := uplinkProbeRunner("sh", "-c", UplinkProbeCommand)
	if err != nil {
		return UplinkUnknown, strings.TrimSpace(firstLine(string(out) + " " + err.Error()))
	}
	return ParseUplinkProbe(out), ""
}

// ProbeIPv6 is the PUBLIC form of the probe, for callers that keep the verdict
// (the exit-node monitor persists it in exit_servers.ipv6_uplink so the page and
// the B273 ladder can show it without ssh-ing on every render).
//
// It accepts the SAME inputs the apply accepts — the exit_servers ssh_target and
// ssh_key_path — and validates the target with the same shape check, because the
// value is operator-writable and this function builds an ssh argv out of it (B266).
// An empty target means "the node name", mirroring SetAdvertisedRoutes.
func ProbeIPv6(nodeHostname, sshTarget, sshKeyPath string) (UplinkVerdict, error) {
	target := strings.TrimSpace(sshTarget)
	if target == "" {
		target = strings.TrimSpace(nodeHostname)
	}
	if target == "" {
		return UplinkUnknown, fmt.Errorf("probe IPv6: no ssh target (exit_servers has neither ssh_target nor a node name)")
	}
	if !IsSafeSSHTarget(target) {
		return UplinkUnknown, fmt.Errorf("probe IPv6(%s): refusing unsafe ssh_target %q (expected [user@]host[:port])", nodeHostname, target)
	}
	keyPath := strings.TrimSpace(sshKeyPath)
	if problem := SSHKeyProblem(keyPath); problem != "" {
		return UplinkUnknown, fmt.Errorf("probe IPv6(%s): %s — %s", nodeHostname, problem, SSHKeyFixHint(keyPath))
	}
	// B544: the CLIENT-path probe (address + route + forwarding + NAT66 + FORWARD +
	// a real dial) is the one implementation; this wrapper keeps the old signature for
	// callers that only need the tri-state.
	ev, err := ProbeIPv6Evidence(nodeHostname, sshTarget, sshKeyPath)
	return ev.Verdict, err
}
