// Pure helpers for building the `tailscale set ...` command line.
//
// Extracted from the body of Client.SetAdvertisedRoutes so the de-dup
// logic, the base-route prepending and the AcceptRoutes flag string can
// all be unit-tested without exec'ing ssh.
//
// Behaviour:
//  1. Always prepend 0.0.0.0/0. Prepend ::/0 ONLY when the relay has a working
//     IPv6 uplink (B538 — see the long note below); dedupe is based on a shared
//     `seen` map.
//  2. Routes keep their order after the base pair, but the same string
//     may not appear twice.
//  3. AcceptRoutes is interpreted as the per-node preference stored in
//     exit_servers.accept_routes:
//     -1 → " --accept-routes=false"
//     0 → ""    (do not pass --accept-routes; legacy behaviour)
//     1 → " --accept-routes=true"
//     Anything outside that range is treated as 0.
//
// B538 (2026-11-28) — THE BASE PAIR IS NOT ALWAYS A PAIR.
//
// Measured live on the operator's installation. A phone (`s24-fe--ned`) on 5G —
// so with a global IPv6 address and a v6 default route — used the relay `aisha`
// as its exit node. `aisha` has NO global IPv6 and no `ip -6 route show default`
// at all (`curl -6` there answers 000), yet this file prepended `::/0`
// unconditionally and headscale approves it (`policy.auto_approve.routes`
// carries ::/0), so the client dutifully sent its whole IPv6 into the tunnel and
// the relay dropped it: `Ip6OutNoRoutes` was 36 627 and climbing.
//
// The symptom was maddening precisely because it is app-specific: Instagram/Meta
// is IPv6-first (`i.instagram.com` has an AAAA record), and its client stack
// hangs on a black-holed v6 connection instead of falling back, so the operator
// saw «YouTube и Telegram работают, Instagram — нет» through the SAME relay that
// carried the working traffic. The second phone (`skybars-1`) was fine only
// because it was not on a v6-enabled network at the time.
//
// A relay that cannot route IPv6 must therefore not advertise `::/0`. The
// capability is probed over the SAME transport the apply uses
// (UplinkProbeCommand in ipv6_uplink.go) and its verdict is threaded through
// every builder here, so the advertised list, the expected list used by the B451
// read-back verification and the ACL/data-plane view cannot disagree.
package headscale

import "strings"

// ExitV4BaseRoute / ExitV6BaseRoute are the two routes that make a node an exit
// node. tailscale set --advertise-routes= replaces the node's route list
// atomically, so a call missing the v4 one turns the relay back into a regular
// node.
const (
	ExitV4BaseRoute = "0.0.0.0/0"
	ExitV6BaseRoute = "::/0"
)

// ExitNodeBaseRoutes is the FULL base pair — the normal case, a relay that can
// route both families. Kept exported because B451's read-back contract greps for
// it; every builder below goes through the capability-aware
// ExitNodeBaseRoutesFor instead of reading this directly.
var ExitNodeBaseRoutes = []string{ExitV4BaseRoute, ExitV6BaseRoute}

// ExitNodeBaseRoutesFor returns the base routes for a relay whose IPv6 capability
// is known: the v4 default always, `::/0` only when the relay can actually route
// IPv6 (B538).
func ExitNodeBaseRoutesFor(hasIPv6 bool) []string {
	if hasIPv6 {
		return append([]string{}, ExitNodeBaseRoutes...)
	}
	return []string{ExitV4BaseRoute}
}

// BuildTailscaleSetRoutes returns the comma-joined route list that
// should go into --advertise-routes=. It always leads with 0.0.0.0/0 and, when
// the relay has an IPv6 uplink, with ::/0 as well; subsequent routes are deduped
// against the base pair and against any earlier caller-supplied route. Order of
// the caller-supplied routes is preserved.
//
// hasIPv6 == false ALSO drops a caller-supplied `::/0`: the caller's list says
// which prefixes this relay owns, while the base pair is this function's
// decision, and resurrecting the v6 default would re-open the black hole B538
// closed.
func BuildTailscaleSetRoutes(routes []string, hasIPv6 bool) string {
	base := ExitNodeBaseRoutesFor(hasIPv6)
	seen := make(map[string]bool, len(base)+len(routes))
	for _, r := range base {
		seen[r] = true
	}
	for _, r := range routes {
		r = strings.TrimSpace(r)
		if r == "" || seen[r] {
			continue
		}
		if !hasIPv6 && r == ExitV6BaseRoute {
			continue
		}
		seen[r] = true
		base = append(base, r)
	}
	return strings.Join(base, ",")
}

// AcceptRoutesFlag returns the `--accept-routes=true|false` flag
// fragment to append to a `tailscale set` command, or "" when AcceptRoutes
// is unset (default behaviour — leave the node's existing flag alone).
//
//	-1 → " --accept-routes=false" (recommended for nodes that co-host
//	                                another VPN server, e.g. Amnezia-AWG;
//	                                without --accept-routes=false the node
//	                                pulls peer subnets into source-routing
//	                                table 52 and Telegram/Google from the
//	                                other VPN get black-holed)
//	 0 → ""                           (do not touch the node flag)
//	 1 → " --accept-routes=true"     (legacy full-accept behaviour)
//
// Any other int is treated as 0.
func AcceptRoutesFlag(acceptRoutes int) string {
	switch acceptRoutes {
	case -1:
		return " --accept-routes=false"
	case 1:
		return " --accept-routes=true"
	default:
		return ""
	}
}

// BuildTailscaleSetArgs is the argv form of the same command, for the LOCAL
// transport (B293): when the exit node IS this host, skygate runs `tailscale
// set …` directly instead of over SSH, so it needs arguments rather than a
// shell string. Single source of truth — BuildTailscaleSetCommand joins this.
func BuildTailscaleSetArgs(routes []string, acceptRoutes int, hasIPv6 bool) []string {
	args := []string{
		"set",
		"--advertise-exit-node",
		"--advertise-routes=" + BuildTailscaleSetRoutes(routes, hasIPv6),
	}
	switch acceptRoutes {
	case -1:
		args = append(args, "--accept-routes=false")
	case 1:
		args = append(args, "--accept-routes=true")
	}
	return args
}

// BuildTailscaleSetCommand is the full command string passed to ssh.
func BuildTailscaleSetCommand(routes []string, acceptRoutes int, hasIPv6 bool) string {
	return "tailscale " + strings.Join(BuildTailscaleSetArgs(routes, acceptRoutes, hasIPv6), " ")
}
