#!/usr/bin/env bash
# check_b538_relay_ipv6.sh — B538 (2026-11-28): A RELAY WITHOUT A WORKING IPv6
# UPLINK MUST NOT ADVERTISE ::/0.
#
# LIVE CASE this contract exists for: the phone `s24-fe--ned` on 5G used the relay
# `aisha` as its exit node. `aisha` has no global IPv6 and no v6 default route, yet it
# advertised ::/0 (headscale approves ::/0 in policy.auto_approve.routes), so every
# client's IPv6 entered the tunnel and died there (`Ip6OutNoRoutes` 36 627). Instagram
# is IPv6-first, so the operator saw «YouTube и Telegram работают, Instagram — нет»,
# while a second phone on a v4-only network was fine — which is why the symptom read as
# a client-side problem for hours.
#
# The contract is deliberately STRUCTURAL: it pins the decision points (the base pair is
# capability-aware, the probe asks the host, the read-back verification uses the SAME
# verdict, the repair pass approves only what is advertised) plus the DB/UI plumbing that
# makes the verdict visible without ssh on render.
#
# Exit codes: 0 = every contract PASSed (SKIP is allowed), 1 = at least one FAIL.

set -u
cd "$(dirname "$0")/.." || exit 1

SKY_TMP="$(mktemp -d "${TMPDIR:-/tmp}/skygate-check.XXXXXX")" || exit 1
trap 'rm -rf "$SKY_TMP"' EXIT

fails=0
passes=0
skips=0

pass() { passes=$((passes + 1)); printf 'PASS  %s\n' "$*"; }
fail() { fails=$((fails + 1)); printf 'FAIL  %s\n' "$*"; }
skip() { skips=$((skips + 1)); printf 'SKIP  %s\n' "$*"; }

# has <file> <literal> — capture-then-match, never `cmd | grep -q` (B235/TD-19: a
# still-writing producer dies of SIGPIPE and pipefail turns success into failure).
has() {
	local file="$1" pat="$2" body
	if [ ! -f "$file" ]; then return 1; fi
	body="$(cat "$file" 2>/dev/null)" || return 1
	case "$body" in
	*"$pat"*) return 0 ;;
	esac
	return 1
}

need() { # need <file> <literal> <label>
	if has "$1" "$2"; then pass "$3"; else fail "$3 — '$2' not found in $1"; fi
}

RA=internal/headscale/route_args.go
UP=internal/headscale/ipv6_uplink.go
RT=internal/headscale/routes.go
VF=internal/headscale/route_verify_b451.go
LA=internal/headscale/local_apply_b293.go
B417=internal/feature/admin/exit_nodes_reconcile_b417.go
MON=internal/monitoring/exit_node_monitor.go
PAGE=internal/feature/admin/exit_nodes_page.go
TPL=internal/handlers/templates/admin/exit_nodes.html
MIG=internal/db/migrations_v0_86_relay_ipv6.go
I18N=internal/i18n/catalog_exit_nodes.go

echo "== A. the base pair is capability-aware =="
need "$RA" 'func ExitNodeBaseRoutesFor(hasIPv6 bool) []string' "A1 ExitNodeBaseRoutesFor exists"
need "$RA" 'if !hasIPv6 && r == ExitV6BaseRoute' "A2 a caller-supplied ::/0 is dropped on a v4-only relay"
need "$RA" 'func BuildTailscaleSetRoutes(routes []string, hasIPv6 bool) string' "A3 the builder takes the verdict"
need "$RA" 'func BuildTailscaleSetArgs(routes []string, acceptRoutes int, hasIPv6 bool) []string' "A4 argv builder takes the verdict"
need "$RA" 'func BuildTailscaleSetCommand(routes []string, acceptRoutes int, hasIPv6 bool) string' "A5 command builder takes the verdict"

echo "== B. the probe asks the host and cannot mis-read an answer =="
need "$UP" 'UplinkProbeMarker = "SKYGATE_UPLINK_V6="' "B1 probe marker is explicit"
need "$UP" 'ip -6 route show default' "B2 a v6 default route is required"
need "$UP" 'scope global' "B3 a global (non-tailnet) address is required"
need "$UP" 'tailscale0' "B4 the tailnet ULA must not count as an uplink"
need "$UP" 'func ParseUplinkProbe(out string) UplinkVerdict' "B5 the parser is pure"
need "$UP" 'func (v UplinkVerdict) HasIPv6() bool { return v != UplinkNo }' "B6 only a positive 'no' withholds ::/0 (unknown keeps old behaviour)"
need "$UP" 'func ProbeIPv6(nodeHostname, sshTarget, sshKeyPath string) (UplinkVerdict, error)' "B7 the public probe exists for the monitor"

echo "== C. every apply path passes the verdict =="
need "$RT" 'probeRelayUplink(keyPath, probeHost, probePort, jumpTarget)' "C1 the ssh apply probes over its own transport"
need "$RT" 'BuildTailscaleSetCommand(routes, acceptRoutes, hasIPv6)' "C2 the ssh apply uses the verdict"
need "$LA" 'probeLocalUplink()' "C3 the local (B293) ladder probes this host"
need "$LA" 'BuildTailscaleSetArgs(routes, acceptRoutes, hasIPv6)' "C4 the local ladder uses the verdict"
need "$LA" 'helperRoutes := strings.Split(BuildTailscaleSetRoutes(routes, hasIPv6), ",")' "C5 the privileged applier gets the same list"

echo "== D. the read-back verification cannot disagree with the apply =="
need "$VF" 'func ExpectedAdvertisedRoutes(routes []string, hasIPv6 bool) []string' "D1 expected list takes the verdict"
need "$VF" 'return VerifyAdvertised(node, ExpectedAdvertisedRoutes(routes, hasIPv6), got)' "D2 verification compares against it"
need "$RT" 'verifyRoutesOnNode(keyPath, host, port, jumpTarget, nodeHostname, routes, acceptRoutes, hasIPv6)' "D3 the apply verifies with its own verdict"

echo "== E. the repair pass approves only what is advertised =="
need "$B417" 'func unapprovedBaseRoutes(n headscale.NodeView) []string' "E1 unapproved-advertised helper exists"
need "$B417" 'return len(unapprovedBaseRoutes(n)) > 0' "E2 the decision is derived from the advertised set"
need "$B417" 'hs.ApproveRoutesForNodeID(id, unapprovedBaseRoutes(n))' "E3 approval uses the same set"

echo "== F. the verdict survives to the page as data, not as an ssh =="
need "$MIG" 'ipv6_uplink INTEGER NOT NULL DEFAULT -1' "F1 v0.86 adds the tri-state column"
need internal/db/driver_sqlite.go '{86, "v0.86 (B538)' "F2 registered in the SQLite chain"
need internal/db/driver_postgres.go '{86, "v0.86 (B538)' "F3 registered in the PostgreSQL chain"
need internal/db/queries.go 'COALESCE(ipv6_uplink, -1)' "F4 the select reads it"
need internal/db/exit_servers.go 'func SetExitServerIPv6Uplink(' "F5 a writer exists"
System.String[]
need "$MON" 'func (m *ExitNodeMonitor) refreshUplinkVerdicts(' "F7 the monitor refreshes verdicts"

echo "== G. B273 ladder + page banner + i18n pair =="
need "$MON" 'v6BlackHole := advertisesV6Base && uplink == headscale.UplinkNo' "G1 advertising ::/0 without IPv6 is detected"
need "$MON" 'case v6BlackHole:' "G2 it is a named ladder branch"
# B545 renegotiated this row: the count moved into the single `IPv6` facts value (three
# different v6 questions, one struct — see ipv6Facts), so the assertion follows it there.
need "$PAGE" '"IPv6":' "G3 the page is given the count"
need "$TPL" 'exit_nodes.health.no_ipv6_banner' "G4 the template renders the banner"
need "$I18N" '"exit_nodes.health.no_ipv6_banner":' "G5 RU+EN banner key"
need "$I18N" '"exit_nodes.health.no_ipv6_banner_help":' "G6 RU+EN help key"

echo "== H. the new Go contracts exist and are tracked =="
if has internal/headscale/route_args_b538_test.go 'TestBuildTailscaleSetRoutes_V4OnlyRelayDoesNotAdvertiseV6Base_B538'; then
	pass "H1 the v4-only builder contract exists"
else
	fail "H1 route_args_b538_test.go is missing the v4-only contract"
fi
if git ls-files --error-unmatch scripts/check_b538_relay_ipv6.sh >/dev/null 2>&1; then
	pass "H2 this script is git-tracked (a .gitignore'd check has shipped before, B274 E.1b)"
elif [ -n "${SKYGATE_ALLOW_UNTRACKED_CHECK:-}" ]; then
	skip "H2 not tracked yet (pre-commit run)"
else
	fail "H2 scripts/check_b538_relay_ipv6.sh is not tracked by git — the operator would pull a check that does not exist"
fi
if has docs/LESSONS.md 'B538'; then pass "H3 LESSONS entry present"; else fail "H3 docs/LESSONS.md has no B538 entry"; fi

echo "== I. the detector actually detects (planted violation, B340-style) =="
PLANT="$SKY_TMP/route_args.go"
cp "$RA" "$PLANT" 2>/dev/null || : >"$PLANT"
# Plant the pre-B538 shape: both bases unconditionally.
printf '\nvar _ = []string{"0.0.0.0/0", "::/0"} // pre-B538: unconditional base pair\n' >>"$PLANT"
if has "$RA" 'func ExitNodeBaseRoutesFor(hasIPv6 bool) []string' && ! has "$PLANT" 'func ExitNodeBaseRoutesFor(hasIPv6 bool) []string'; then
	:
fi
# The violation we must catch is "the builder stopped taking the verdict".
cat >"$PLANT" <<'EOF'
func BuildTailscaleSetRoutes(routes []string) string { return "0.0.0.0/0,::/0" }
EOF
if has "$PLANT" 'func BuildTailscaleSetRoutes(routes []string) string' && ! has "$PLANT" 'hasIPv6 bool'; then
	pass "I1 a capability-blind builder is caught by the A3 pattern"
else
	fail "I1 the A3 pattern would NOT catch a capability-blind builder (contract is vacuous)"
fi
# And the positive case: the real file must not look like the planted one.
if has "$RA" 'hasIPv6 bool' ; then pass "I2 the real builder passes the same predicate"; else fail "I2 the real builder does not match the A3/A4 predicate"; fi

echo
printf 'B538: %d passed, %d failed, %d skipped\n' "$passes" "$fails" "$skips"
if [ "$fails" -gt 0 ]; then
	exit 1
fi
exit 0