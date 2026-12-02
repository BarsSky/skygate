// mtu_b547.go — B547 (2026-12-01)
//
// THE PATH MTU IS PART OF AN EXIT NODE'S HEALTH, AND NOTHING MEASURED IT.
//
// emilia's provider hands it a v6 path with MTU 1456 while the interface reports 1500 and
// `net.ipv4.tcp_mtu_probing` is 0: every full-size segment is dropped upstream and only an
// ICMPv6 «packet too big» can teach the kernel the real size. When that PTB is rate-limited
// or lost, the connection stalls. Measured live on the relay:
//
//	ping -6 -s 1408 (1456 bytes)  → OK
//	ping -6 -s 1410 (1458 bytes)  → FAIL          ← the boundary is exactly 1456
//	ip -6 route get 2001:4860:4860::8888 → ... mtu 1456
//	sysctl net.ipv4.tcp_mtu_probing = 0
//
// while karolina on the same tailnet answers `-s 1450` fine (path 1500) and has probing=1.
// That is the whole difference between the relay whose IPv6 «flaps» and the ones that do
// not — and the probe in B544/B546 could not see it: it dials fresh connections, which
// sometimes get their PTB and sometimes do not.
//
// Two consequences the block acts on:
//
//  1. the operator needs the FACTS (interface MTU, learned path MTU, probing, MSS clamp),
//     so the page can say «PMTU 1456 < MTU 1500 and probing is off — large packets may
//     vanish» instead of alternating between online and degraded;
//  2. a relay that forwards clients with the CLIENT's MSS can black-hole their handshakes
//     too, which is why the provisioning script now installs MSS clamping for both
//     families and enables TCP MTU probing.
package headscale

import (
	"fmt"
	"strconv"
	"strings"
)

// MTUProbeMarker is the single line the MTU probe prints.
const MTUProbeMarker = "SKYGATE_MTU_DETAIL"

// MTUProbeCommand is the read-only probe. No single quotes inside: the whole script is
// already wrapped in `sh -c '...'`, and a nested quote is how the first version of this
// command would have silently expanded `$5` inside awk.
const MTUProbeCommand = `sh -c '
ifc=""
line=$(ip -6 route show default 2>/dev/null | head -1)
[ -z "$line" ] && line=$(ip -4 route show default 2>/dev/null | head -1)
set -- $line
while [ $# -gt 0 ]; do
  if [ "$1" = dev ]; then ifc=$2; break; fi
  shift
done
ifmtu=0
[ -n "$ifc" ] && ifmtu=$(cat /sys/class/net/$ifc/mtu 2>/dev/null || echo 0)
pmtu6=0
rline=$(ip -6 route get 2001:4860:4860::8888 2>/dev/null)
case "$rline" in
  *" mtu "*) rest=${rline##* mtu }; pmtu6=${rest%% *};;
esac
probing=$(sysctl -n net.ipv4.tcp_mtu_probing 2>/dev/null || echo "?")
clamp4=$(iptables -t mangle -S FORWARD 2>/dev/null | grep -c TCPMSS)
clamp6=$(ip6tables -t mangle -S FORWARD 2>/dev/null | grep -c TCPMSS)
echo "SKYGATE_MTU_DETAIL iface=${ifc:-none} ifmtu=${ifmtu:-0} pmtu6=${pmtu6:-0} probing=${probing:-?} clamp4=${clamp4:-0} clamp6=${clamp6:-0}"
'`

// MTUEvidence is what the probe answered. Every field is a MEASURED fact; zero/empty
// means «not measured», never «healthy».
type MTUEvidence struct {
	Iface string
	// IFMTU is the interface MTU of the default route's device (1500 on a typical VPS).
	IFMTU int
	// PMTU6 is the path MTU for IPv6 the KERNEL has learned (from ICMPv6 PTB). 0 = no
	// cached value: nothing has taught the kernel yet.
	PMTU6 int
	// Probing is net.ipv4.tcp_mtu_probing: "1" enabled, "0" disabled, "?" unknown.
	Probing string
	// Clamp4/Clamp6 count MSS-clamping rules in the mangle FORWARD chain.
	Clamp4 int
	Clamp6 int
	// Detail is the probe's own line, for the journal and the page.
	Detail string
}

// ParseMTUEvidence reads the marker line. Pure, so every combination is testable.
func ParseMTUEvidence(out string) MTUEvidence {
	ev := MTUEvidence{Probing: "?"}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, MTUProbeMarker+" ") {
			continue
		}
		ev.Detail = line
		for _, kv := range strings.Fields(strings.TrimPrefix(line, MTUProbeMarker+" ")) {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			switch k {
			case "iface":
				ev.Iface = v
			case "ifmtu":
				ev.IFMTU = atoiOrZero(v)
			case "pmtu6":
				ev.PMTU6 = atoiOrZero(v)
			case "probing":
				ev.Probing = v
			case "clamp4":
				ev.Clamp4 = atoiOrZero(v)
			case "clamp6":
				ev.Clamp6 = atoiOrZero(v)
			}
		}
	}
	return ev
}

func atoiOrZero(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}

// BlackHoleRisk answers the one question the page needs: is this relay known to send
// packets larger than its path can carry, WITHOUT the kernel's MTU probing to recover?
//
// Both halves are required. A reduced path MTU alone is fine once probing is on (the
// kernel probes down); probing alone is fine when the path is full-size. Only the
// combination is the «large packets vanish» class that made emilia flap.
func (e MTUEvidence) BlackHoleRisk() bool {
	return e.IFMTU > 0 && e.PMTU6 > 0 && e.PMTU6 < e.IFMTU && e.Probing != "1"
}

// Describe is the one-line journal/page form.
func (e MTUEvidence) Describe() string {
	if e.Detail != "" {
		return strings.TrimPrefix(e.Detail, MTUProbeMarker+" ")
	}
	return "not measured"
}

// MTUEvidenceKey is the global_settings key holding one relay's last MTU evidence. Shared
// by the writer (the exit-node monitor) and the reader (the page), like B544's v6 key.
func MTUEvidenceKey(host string) string {
	return "exit.mtu_probe." + strings.ToLower(strings.TrimSpace(host))
}

// ProbeMTU asks the relay over the same transport the route apply uses. Target validation
// is the same as ProbeIPv6Evidence's (B266: the value is operator-writable).
func ProbeMTU(nodeHostname, sshTarget, sshKeyPath string) (MTUEvidence, error) {
	target := strings.TrimSpace(sshTarget)
	if target == "" {
		target = strings.TrimSpace(nodeHostname)
	}
	if target == "" {
		return MTUEvidence{}, fmt.Errorf("probe MTU: no ssh target")
	}
	if !IsSafeSSHTarget(target) {
		return MTUEvidence{}, fmt.Errorf("probe MTU(%s): refusing unsafe ssh_target %q", nodeHostname, target)
	}
	keyPath := strings.TrimSpace(sshKeyPath)
	if problem := SSHKeyProblem(keyPath); problem != "" {
		return MTUEvidence{}, fmt.Errorf("probe MTU(%s): %s — %s", nodeHostname, problem, SSHKeyFixHint(keyPath))
	}
	host, port := splitSSHTarget(target)
	argv := buildSetAdvertisedRoutesArgv(keyPath, host, port, MTUProbeCommand, "")
	out, err := uplinkProbeRunner("ssh", argv...)
	if err != nil {
		ev := ParseMTUEvidence(out)
		return ev, fmt.Errorf("probe MTU(%s): ssh: %s", nodeHostname, strings.TrimSpace(firstLine(string(out)+" "+err.Error())))
	}
	return ParseMTUEvidence(out), nil
}
