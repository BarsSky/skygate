// ipv6_path_b544.go — B544 (2026-11-30)
//
// B538 asked the relay «есть ли у тебя IPv6» and withheld `::/0` on a definite NO. The
// operator's next report shows why that was necessary but not sufficient: Instagram on a
// phone over 4G — a v6-first network — still hung on relays that DO have a global v6
// address and a default route.
//
// The missing question is the CLIENT path. A Tailscale client sends its traffic into the
// tunnel with a TAILNET source (the exit node's kernel sees `fd7a:115c:a1e0::/48`, not the
// phone's carrier address). For that packet to reach the internet the relay must
//
//	(a) forward IPv6 at all,
//	(b) rewrite the ULA source with NAT66 — a ULA is not routable upstream, and the
//	    provider's ingress filter drops it (BCP38), and
//	(c) allow it in the FORWARD chain, which a host running docker usually DROPs.
//
// `provision_b412.go` wrote `net.ipv6.conf.all.forwarding=1` into a sysctl FILE (applied
// with `|| true`, never verified) and installed NAT rules for IPv4 ONLY — so on a
// skygate-provisioned relay v6 packets died silently while every check said "the host has
// IPv6". That is the mechanism behind «Instagram on 4G hangs, YouTube and Telegram work».
//
// So the probe now measures the PATH, piece by piece, and answers `yes` only when every
// piece answered:
//
//	addr  — a global (scope global) address outside tailscale0
//	route — a v6 default route
//	fwd   — net.ipv6.conf.all.forwarding = 1
//	nat   — MASQUERADE/SNAT in ip6tables nat/POSTROUTING
//	fw6   — an ACCEPT in the ip6tables FORWARD chain
//	dial  — a REAL v6 connection from the relay (curl; 2 = curl missing = not measured)
//
// `no` names the first missing piece (`reason=nonat66` …). A probe that cannot run stays
// `unknown`, which never withdraws `::/0` — the B538 rule: a guess must not change what
// the relay advertises, only a measurement may.
package headscale

import (
	"fmt"
	"strings"
)

// UplinkProbeDetailMarker carries the per-piece evidence line.
const UplinkProbeDetailMarker = "SKYGATE_UPLINK_V6_DETAIL"

// IPv6PathCheck is one measured piece of the client path.
type IPv6PathCheck string

const (
	PathAddr     IPv6PathCheck = "addr"
	PathRoute    IPv6PathCheck = "route"
	PathForward  IPv6PathCheck = "fwd"
	PathNAT66    IPv6PathCheck = "nat"
	PathForward6 IPv6PathCheck = "fw6"
	PathDial     IPv6PathCheck = "dial"
)

// UplinkEvidence is the full answer: the tri-state verdict plus WHY.
type UplinkEvidence struct {
	Verdict UplinkVerdict
	// Reason names the first missing piece ("noaddr", "nonat66", …) — "" when ok.
	Reason string
	// Pieces is the raw answer per check (dial: 0 fail, 1 ok, 2 not measured).
	Pieces map[IPv6PathCheck]int
	// Detail is the probe's own evidence line, verbatim, for the page and the journal.
	Detail string
}

// Missing returns the pieces that answered "no", in path order.
func (e UplinkEvidence) Missing() []string {
	order := []IPv6PathCheck{PathAddr, PathRoute, PathForward, PathNAT66, PathForward6, PathDial}
	var out []string
	for _, k := range order {
		if v, ok := e.Pieces[k]; ok && v == 0 {
			out = append(out, string(k))
		}
	}
	return out
}

// UplinkEvidenceKey is the global_settings key that holds one relay's last evidence
// line. Shared by the writer (the exit-node monitor) and the reader (the page), so the
// two can never disagree about where the diagnostic lives.
func UplinkEvidenceKey(host string) string {
	return "exit.v6_probe." + strings.ToLower(strings.TrimSpace(host))
}

// Describe is the one-line journal/page form: "no (reason nat)".
func (e UplinkEvidence) Describe() string {
	if e.Reason != "" {
		return fmt.Sprintf("%s (reason %s)", e.Verdict, e.Reason)
	}
	return e.Verdict.String()
}

// ClientPathProbeCommand is the B544 probe: the same POSIX sh the apply uses, over the
// same transport. It prints one detail line and one verdict line in a shape B538's parser
// already understands.
const ClientPathProbeCommand = `sh -c '
addr=0; route=0; fwd=0; nat=0; fw6=0; dial=2
ip -6 -br addr show scope global 2>/dev/null | grep -v "^tailscale0" | grep -q . && addr=1
ip -6 route show default 2>/dev/null | grep -q . && route=1
[ "$(sysctl -n net.ipv6.conf.all.forwarding 2>/dev/null)" = "1" ] && fwd=1
ip6tables -t nat -S POSTROUTING 2>/dev/null | grep -qE "MASQUERADE|SNAT" && nat=1
ip6tables -S FORWARD 2>/dev/null | grep -qE "ACCEPT|policy ACCEPT" && fw6=1
if command -v curl >/dev/null 2>&1 && [ "$route" = "1" ]; then
  dial=0
  curl -6 -sS -m 4 -o /dev/null "https://[2606:4700:4700::1111]/" 2>/dev/null && dial=1
fi
reason=""
if [ "$addr" = "0" ]; then reason=noaddr
elif [ "$route" = "0" ]; then reason=noroute
elif [ "$fwd" = "0" ]; then reason=noforwarding
elif [ "$nat" = "0" ]; then reason=nonat66
elif [ "$fw6" = "0" ]; then reason=noforward6
elif [ "$dial" = "0" ]; then reason=nodial
fi
echo "SKYGATE_UPLINK_V6_DETAIL addr=$addr route=$route fwd=$fwd nat=$nat fw6=$fw6 dial=$dial"
if [ -n "$reason" ]; then echo "SKYGATE_UPLINK_V6=no reason=$reason"; else
  if [ "$dial" = "2" ]; then echo "SKYGATE_UPLINK_V6=unknown"; else echo "SKYGATE_UPLINK_V6=yes"; fi
fi
'`

// ParseUplinkEvidence reads both marker lines. Pure, so every combination of pieces is
// testable without a host.
func ParseUplinkEvidence(out string) UplinkEvidence {
	ev := UplinkEvidence{Verdict: UplinkUnknown, Pieces: map[IPv6PathCheck]int{}}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, UplinkProbeDetailMarker+" "):
			ev.Detail = line
			for _, kv := range strings.Fields(strings.TrimPrefix(line, UplinkProbeDetailMarker+" ")) {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || v == "" {
					continue
				}
				n := 0
				bad := false
				for _, r := range v {
					if r < '0' || r > '9' {
						bad = true
						break
					}
					n = n*10 + int(r-'0')
				}
				if !bad {
					ev.Pieces[IPv6PathCheck(k)] = n
				}
			}
		case line == UplinkProbeMarker+"yes":
			ev.Verdict = UplinkYes
		case line == UplinkProbeMarker+"no" || strings.HasPrefix(line, UplinkProbeMarker+"no "):
			ev.Verdict = UplinkNo
			ev.Reason = strings.TrimSpace(strings.TrimPrefix(line, UplinkProbeMarker+"no"))
			ev.Reason = strings.TrimSpace(strings.TrimPrefix(ev.Reason, "reason="))
		case line == UplinkProbeMarker+"unknown":
			ev.Verdict = UplinkUnknown
		}
	}
	return ev
}

// ProbeIPv6Evidence is ProbeIPv6 plus the evidence, for callers that keep it (the
// exit-node monitor stores it, so the page can name the missing piece without ssh-ing).
// The target validation is the same as ProbeIPv6's — one implementation, two returns.
func ProbeIPv6Evidence(nodeHostname, sshTarget, sshKeyPath string) (UplinkEvidence, error) {
	target := strings.TrimSpace(sshTarget)
	if target == "" {
		target = strings.TrimSpace(nodeHostname)
	}
	if target == "" {
		return UplinkEvidence{Verdict: UplinkUnknown}, fmt.Errorf("probe IPv6: no ssh target (exit_servers has neither ssh_target nor a node name)")
	}
	if !IsSafeSSHTarget(target) {
		return UplinkEvidence{Verdict: UplinkUnknown}, fmt.Errorf("probe IPv6(%s): refusing unsafe ssh_target %q (expected [user@]host[:port])", nodeHostname, target)
	}
	keyPath := strings.TrimSpace(sshKeyPath)
	if problem := SSHKeyProblem(keyPath); problem != "" {
		return UplinkEvidence{Verdict: UplinkUnknown}, fmt.Errorf("probe IPv6(%s): %s — %s", nodeHostname, problem, SSHKeyFixHint(keyPath))
	}
	host, port := splitSSHTarget(target)
	argv := buildSetAdvertisedRoutesArgv(keyPath, host, port, ClientPathProbeCommand, "")
	out, err := uplinkProbeRunner("ssh", argv...)
	if err != nil {
		ev := ParseUplinkEvidence(out)
		ev.Verdict = UplinkUnknown
		return ev, fmt.Errorf("probe IPv6(%s): ssh: %s", nodeHostname, strings.TrimSpace(firstLine(string(out)+" "+err.Error())))
	}
	return ParseUplinkEvidence(out), nil
}
