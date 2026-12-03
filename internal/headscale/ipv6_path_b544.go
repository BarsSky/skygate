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
//	nat   — a MASQUERADE/SNAT rule that POSTROUTING can reach and that covers the
//	        tailnet ULA (B545: the rule may live in a chain POSTROUTING jumps to —
//	        Tailscale's own `ts-postrouting` is where it normally lives)
//	fw6   — an ACCEPT in the ip6tables FORWARD chain
//	dial  — a REAL v6 connection from the relay to ANY of three independent v6 networks
//	        (curl; 2 = curl missing = not measured). One provider's routing must not decide
//	        the verdict: measured live, one target failed for minutes while others answered.
//	        B548 — `dial` means the TCP CONNECT succeeded, nothing more (see PathTLS).
//
// `no` names the first missing piece (`reason=nonat66` …). A probe that cannot run stays
// `unknown`, which never withdraws `::/0` — the B538 rule: a guess must not change what
// the relay advertises, only a measurement may.
//
// B545 (2026-12-01): the first version of the `nat` piece grepped ONLY the direct rules of
// POSTROUTING, so three relays that route IPv6 perfectly (through Tailscale's chained SNAT)
// were reported `nonat66` and shown as «degraded» while carrying traffic. The lesson is the
// whole reason this file now ships RULES instead of a boolean: a negative measurement must
// name the mechanism it looked for, and the mechanism is a chain graph plus a source range.
//
// B548 (2026-12-02): `dial` USED TO REQUIRE A COMPLETED TLS HANDSHAKE, and that one word made
// the probe judge the relay by something no client asks of it — «почему постоянно скачет emilia».
// The probe ran `curl -6 https://<target>/` and set dial=1 only when curl exited 0, so the relay's
// OWN end-to-end egress (DNS + TCP + TLS + HTTP, on the relay's OWN path MTU) decided whether a
// relay that was serving phones was called healthy. A relay is not a proxy: it FORWARDS packets,
// and the client's TLS runs end-to-end with the destination, so the relay's own handshake can stall
// (emilia: path MTU 1456 vs interface 1500, `tcp_mtu_probing=0`) while its clients are served
// perfectly — their packets enter the tunnel at MTU 1280 and never meet that cliff. `dial` is now
// the TCP CONNECT alone (proven by curl's own `%{time_connect}`) and the handshake moved to `tls`,
// which is INFORMATIONAL: reported, visible on the page, deciding nothing.
//
// The remaining flapping is a second, independent defect and is NOT fixed here: measured live on
// emilia, four consecutive rounds failed at the TCP level itself (`time_connect=0.000000`,
// `time_total=2.002` — the connect timeout) and the next four answered in 26–50 ms. A bursty uplink
// sampled by a 5-minute tick will produce runs of NO, which is why the MONITOR judges the relay
// over a window instead of a sample (internal/monitoring/exit_verdict_b548.go).

package headscale

import (
	"fmt"
	"net/netip"
	"strings"
)

// UplinkProbeDetailMarker carries the per-piece evidence line.
const UplinkProbeDetailMarker = "SKYGATE_UPLINK_V6_DETAIL"

// UplinkNAT6Marker prefixes ONE MASQUERADE/SNAT rule the probe found in the
// ip6tables nat table (B545).
//
// WHY THE RULES ARE SHIPPED INSTEAD OF A BOOLEAN. The B544 probe restricted its search to
// the POSTROUTING chain — i.e. it demanded the rule directly in that chain. Tailscale
// installs its own SNAT one jump deeper (`POSTROUTING → ts-postrouting → MASQUERADE -m mark 0x40000`), which is
// the normal, working mechanism: the operator's relays carried real v6 traffic
// through it (194K packets / 23 MB on one) while the probe called the path broken.
// Whether a rule can carry the client's traffic is a question about CHAINS and
// SOURCES, not about the one line a grep happened to look at, so the probe now
// reports the rules and Go judges them.
const UplinkNAT6Marker = "SKYGATE_UPLINK_V6_NAT6="

// TailnetV6SourceCIDR is the range a Tailscale client's packet carries into the
// exit node: the tailnet ULA, NOT the phone's carrier address. A NAT66 rule that
// does not cover it cannot save the packet from the provider's BCP38 ingress
// filter, so it must not count as NAT66 for the client path.
const TailnetV6SourceCIDR = "fd7a:115c:a1e0::/48"

// tailnetV6SourceAddr is one address inside TailnetV6SourceCIDR, used for the
// prefix-containment test (netip.Prefix.Contains answers per address).
var tailnetV6SourceAddr = netip.MustParseAddr("fd7a:115c:a1e0::1")

// nat6Sources are the target names that perform source translation.
var nat6Sources = map[string]bool{"MASQUERADE": true, "SNAT": true}

// IPv6PathCheck is one measured piece of the client path.
type IPv6PathCheck string

const (
	PathAddr     IPv6PathCheck = "addr"
	PathRoute    IPv6PathCheck = "route"
	PathForward  IPv6PathCheck = "fwd"
	PathNAT66    IPv6PathCheck = "nat"
	PathForward6 IPv6PathCheck = "fw6"
	PathDial     IPv6PathCheck = "dial"
	// PathTLS is INFORMATIONAL (B548): whether the relay's own HTTPS handshake completed.
	// It is deliberately NOT part of Missing() or of the verdict ladder — a relay whose own
	// TLS stalls on a reduced path MTU still forwards clients' traffic perfectly (the
	// tunnel caps their MTU at 1280), and letting that stall decide "the node has no IPv6"
	// is what made emilia flap while it was serving phones.
	PathTLS IPv6PathCheck = "tls"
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
	// NAT6Rules are the MASQUERADE/SNAT rules found anywhere in the nat table
	// (B545), verbatim. Pieces[PathNAT66] is decided from these by
	// nat6CoversTailnet — a rule in a chain POSTROUTING never jumps to does not
	// count, and neither does one whose source cannot cover the tailnet ULA.
	NAT6Rules []string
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
addr=0; route=0; fwd=0; nat=0; fw6=0; dial=2; tls=2
ip -6 -br addr show scope global 2>/dev/null | grep -v "^tailscale0" | grep -q . && addr=1
ip -6 route show default 2>/dev/null | grep -q . && route=1
[ "$(sysctl -n net.ipv6.conf.all.forwarding 2>/dev/null)" = "1" ] && fwd=1
nattable=$(ip6tables -t nat -S 2>/dev/null)
if printf "%s\n" "$nattable" | grep -qE -- "-j (MASQUERADE|SNAT)([[:space:]]|$)"; then nat=1; fi
if [ -n "$nattable" ]; then printf "%s\n" "$nattable" | sed "s/^/SKYGATE_UPLINK_V6_NAT6=/"; fi
ip6tables -S FORWARD 2>/dev/null | grep -qE "ACCEPT|policy ACCEPT" && fw6=1
if command -v curl >/dev/null 2>&1 && [ "$route" = "1" ]; then
  dial=0
  for u in "https://[2606:4700:4700::1111]/" "https://[2001:4860:4860::8888]/" "https://ipv6.google.com/"; do
    out=$(curl -6 -sS -m 3 --connect-timeout 2 -o /dev/null -w "%{http_code} %{time_connect}" "$u" 2>/dev/null)
    code=${out%% *}; conn=${out##* }
    case "$conn" in ""|0.000000) ;; *) dial=1 ;; esac
    case "$code" in 2??|3??) tls=1 ;; esac
    [ "$dial" = "1" ] && [ "$tls" = "1" ] && break
  done
  if [ "$dial" = "1" ] && [ "$tls" = "2" ]; then tls=0; fi
fi
reason=""
if [ "$addr" = "0" ]; then reason=noaddr
elif [ "$route" = "0" ]; then reason=noroute
elif [ "$fwd" = "0" ]; then reason=noforwarding
elif [ "$nat" = "0" ]; then reason=nonat66
elif [ "$fw6" = "0" ]; then reason=noforward6
elif [ "$dial" = "0" ]; then reason=nodial
fi
echo "SKYGATE_UPLINK_V6_DETAIL addr=$addr route=$route fwd=$fwd nat=$nat fw6=$fw6 dial=$dial tls=$tls"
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
		case strings.HasPrefix(line, UplinkNAT6Marker):
			// B545: one rule per line, verbatim. Whether it can carry the client's
			// traffic is decided below (chain reachability + source range), not by its
			// presence here.
			if rule := strings.TrimSpace(strings.TrimPrefix(line, UplinkNAT6Marker)); rule != "" {
				ev.NAT6Rules = append(ev.NAT6Rules, rule)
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
	return ev.reconcileNAT6()
}

// reconcileNAT6 lets the MEASURED rules decide the `nat` piece (B545), then
// re-derives the verdict from the final pieces so the verdict line and the
// evidence can never disagree.
//
// The shell sets nat=1 as soon as ANY MASQUERADE/SNAT rule exists; here the
// reachability and the source range decide. Only a rule this parser actually saw
// may downgrade the piece — an empty list means the markers were lost (an ssh
// banner, a truncated read), not that the table is empty, and «we could not read
// it» must not turn into «there is no NAT66».
func (e UplinkEvidence) reconcileNAT6() UplinkEvidence {
	if e.Detail == "" {
		return e
	}
	switch {
	case nat6CoversTailnet(e.NAT6Rules):
		e.Pieces[PathNAT66] = 1
	case len(e.NAT6Rules) > 0 && e.Pieces[PathNAT66] == 1:
		e.Pieces[PathNAT66] = 0
	}
	if !hasAllPathPieces(e.Pieces) {
		return e
	}
	e.Verdict, e.Reason = verdictFromPieces(e.Pieces)
	return e
}

// nat6CoversTailnet answers the operational question: does a source-translating
// rule that POSTROUTING can actually reach cover the tailnet ULA?
func nat6CoversTailnet(rules []string) bool {
	for _, rule := range nat6ReachableFromPostrouting(rules) {
		if nat6RuleCoversTailnet(rule) {
			return true
		}
	}
	return false
}

// nat6ReachableFromPostrouting keeps the MASQUERADE/SNAT rules whose chain is
// reachable from POSTROUTING. A rule in a chain nobody jumps to translates
// nothing, so it must not reassure anybody.
func nat6ReachableFromPostrouting(rules []string) []string {
	// chain -> chains it jumps to
	jumps := map[string][]string{}
	for _, rule := range rules {
		fields := strings.Fields(rule)
		chain, ok := ruleChain(fields)
		if !ok {
			continue
		}
		if target, ok := ruleJumpTarget(fields); ok && !nat6Sources[target] {
			jumps[chain] = append(jumps[chain], target)
		}
	}
	reachable := map[string]bool{"POSTROUTING": true}
	queue := []string{"POSTROUTING"}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range jumps[cur] {
			if !reachable[next] {
				reachable[next] = true
				queue = append(queue, next)
			}
		}
	}
	var out []string
	for _, rule := range rules {
		fields := strings.Fields(rule)
		chain, ok := ruleChain(fields)
		if !ok || !reachable[chain] {
			continue
		}
		if target, ok := ruleJumpTarget(fields); ok && nat6Sources[target] {
			out = append(out, rule)
		}
	}
	return out
}

// nat6RuleCoversTailnet reports whether one rule can translate the CLIENT's
// source address. No `-s` (and no negative source) means "everything"; a prefix
// or an address must actually contain the tailnet ULA.
func nat6RuleCoversTailnet(rule string) bool {
	src, ok := ruleSource(rule)
	if !ok || src == "" {
		return true
	}
	if strings.HasPrefix(src, "!") {
		// `! -s fd7a:…` means "everything EXCEPT the tailnet" — the opposite of
		// what the client path needs, however broad the rule is.
		return false
	}
	if prefix, err := netip.ParsePrefix(src); err == nil {
		return prefix.Contains(tailnetV6SourceAddr)
	}
	if addr, err := netip.ParseAddr(src); err == nil {
		return addr == tailnetV6SourceAddr
	}
	return false
}

// ruleChain reads the chain a `-A` rule is attached to.
func ruleChain(fields []string) (string, bool) {
	if len(fields) >= 2 && fields[0] == "-A" {
		return fields[1], true
	}
	return "", false
}

// ruleJumpTarget reads a rule's `-j`/`--jump` target.
func ruleJumpTarget(fields []string) (string, bool) {
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "-j" || fields[i] == "--jump" {
			return fields[i+1], true
		}
	}
	return "", false
}

// ruleSource reads a rule's `-s`/`--source`, marking a negated source with a
// leading "!" so the caller cannot mistake it for a restriction to that range.
func ruleSource(rule string) (string, bool) {
	fields := strings.Fields(rule)
	for i := 0; i < len(fields); i++ {
		if fields[i] != "-s" && fields[i] != "--source" {
			continue
		}
		negated := i > 0 && fields[i-1] == "!"
		if i+1 >= len(fields) {
			return "", false
		}
		value := fields[i+1]
		if value == "!" {
			// `-s ! <prefix>` is the older spelling of the negation.
			if i+2 >= len(fields) {
				return "", false
			}
			return "!" + fields[i+2], true
		}
		if negated {
			return "!" + value, true
		}
		return value, true
	}
	return "", false
}

// hasAllPathPieces guards the recomputation: a truncated detail line must leave
// the shell's verdict alone rather than invent failures for absent pieces.
func hasAllPathPieces(p map[IPv6PathCheck]int) bool {
	for _, k := range []IPv6PathCheck{PathAddr, PathRoute, PathForward, PathNAT66, PathForward6, PathDial} {
		if _, ok := p[k]; !ok {
			return false
		}
	}
	return true
}

// verdictFromPieces is the ONE decision ladder: first missing piece names the
// reason; a missing curl (dial=2) with everything else in place is "unknown".
func verdictFromPieces(p map[IPv6PathCheck]int) (UplinkVerdict, string) {
	for _, step := range []struct {
		piece  IPv6PathCheck
		reason string
	}{
		{PathAddr, "noaddr"},
		{PathRoute, "noroute"},
		{PathForward, "noforwarding"},
		{PathNAT66, "nonat66"},
		{PathForward6, "noforward6"},
		{PathDial, "nodial"},
	} {
		if p[step.piece] == 0 {
			return UplinkNo, step.reason
		}
	}
	if p[PathDial] == 2 {
		return UplinkUnknown, ""
	}
	return UplinkYes, ""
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
