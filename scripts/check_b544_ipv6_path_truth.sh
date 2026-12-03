#!/usr/bin/env bash
# check_b544_ipv6_path_truth.sh
#
# 2026-11-30 (B544) — the operator, after B538:
#
#   «Какие есть предложения по решению с маршрутизацией трафика ipv6? Сейчас инстаграмм на
#    телефоне грузит по мобильной сети с проблемами даже на 4g что может рубить трафик и чего
#    не хватает?»
#
# WHY (measured in the code). B538 asked «есть ли у релея IPv6» and withheld `::/0` on a
# definite NO — necessary, not sufficient. A Tailscale client's packet reaches the exit node
# with a TAILNET source (`fd7a:115c:a1e0::/48`), so before it can leave the relay needs
# forwarding AND a NAT66 rule (a ULA is not routable upstream; the provider's ingress filter
# drops it) AND an ACCEPT in the ip6tables FORWARD chain (docker installs default it to
# DROP). `provision_b412.go` wrote `net.ipv6.conf.all.forwarding=1` into a sysctl FILE with
# `|| true` (never verified) and installed NAT rules for IPv4 ONLY — so on a
# skygate-provisioned relay v6 packets died silently while every check said "the host has
# IPv6". That is the mechanism behind «Instagram on 4G hangs, YouTube and Telegram work»:
# Meta is v6-first and its stack does not fall back quickly on a black-holed v6 path.
#
# WHAT IT PINS
#   A. the probe measures the CLIENT PATH piece by piece (addr/route/fwd/nat/fw6/dial),
#      answers `yes` only when every piece passed, names the first missing one, and stays
#      `unknown` (which never withdraws `::/0`) when it cannot ask or curl is absent;
#   B. the B538 parser still understands both formats, and a measured `no` still withdraws
#      `::/0` while `unknown` never does;
#   C. the provisioning script installs NAT66 + v6 FORWARD (idempotent: -C before -A),
#      verifies forwarding instead of trusting `|| true`, and SKIPS the v6 block on a
#      host with no v6 uplink (a v4-only relay is legal);
#   D. the health probe asks the v6 questions, reports NAT66/forward6/per-piece facts, and
#      its verdict accuses only a relay that HAS v6;
#   E. the page shows the per-relay evidence, the monitor persists it, i18n pairs exist,
#      tests are tracked, catalog + index are registered.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
PROBE=internal/headscale/ipv6_path_b544.go
PROV=internal/exitnode/provision_b412.go
HEALTH=internal/exitnode/health_b417_1.go
PAGE=internal/feature/admin/exit_nodes_page.go
TPL=internal/handlers/templates/admin/exit_nodes.html
MON=internal/monitoring/exit_node_monitor.go
[ -f "$PROBE" ] && [ -f "$PROV" ] && [ -f "$HEALTH" ] || {
  printf 'B544: cannot locate the IPv6 path sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B544 — the IPv6 CLIENT path is measured, not assumed"

# --- A: the probe measures the path ------------------------------------------------
A_MISS=""
for piece in 'PathAddr     IPv6PathCheck = "addr"' 'PathRoute    IPv6PathCheck = "route"' \
             'PathForward  IPv6PathCheck = "fwd"' 'PathNAT66    IPv6PathCheck = "nat"' \
             'PathForward6 IPv6PathCheck = "fw6"' 'PathDial     IPv6PathCheck = "dial"'; do
  grep -qF "$piece" "$PROBE" || A_MISS="${A_MISS}the probe lost the piece: ${piece}"$'\n'
done
grep -q 'const ClientPathProbeCommand = `sh -c' "$PROBE" \
  || A_MISS="${A_MISS}ClientPathProbeCommand is missing"$'\n'
grep -q 'net.ipv6.conf.all.forwarding' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not ask whether forwarding is on"$'\n'
# B545 renegotiated THIS row: it used to REQUIRE the narrow grep '... -S POSTROUTING', i.e.
# it pinned the very defect that reported three working relays as «nonat66» (their NAT66
# lives in Tailscale's ts-postrouting chain). The piece still exists — it is now read from
# the whole nat table and judged in Go (chain reachability + tailnet source range), so the
# assertion moved with it; the B545 contract guards the new judgement.
grep -q 'ip6tables -t nat -S 2>/dev/null' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not read the ip6tables nat table"$'\n'
grep -q 'SKYGATE_UPLINK_V6_NAT6=' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not ship the NAT66 rules (B545: a boolean cannot be checked for reachability and source)"$'\n'
grep -q 'curl -6' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not make a REAL v6 connection — «адрес есть» would still be the whole test"$'\n'
grep -q 'dial=2' "$PROBE" \
  || A_MISS="${A_MISS}a missing curl is not treated as «not measured» — it would be a false NO"$'\n'
grep -q 'func ParseUplinkEvidence(out string) UplinkEvidence {' "$PROBE" \
  || A_MISS="${A_MISS}ParseUplinkEvidence is missing"$'\n'
if [ -z "$A_MISS" ]; then ok "A: the probe answers addr/route/fwd/nat/fw6/dial, and curl-absent is «not measured»"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the B538 rule is preserved -------------------------------------------------
B_MISS=""
grep -q 'func (v UplinkVerdict) HasIPv6() bool { return v != UplinkNo }' internal/headscale/ipv6_uplink.go \
  || B_MISS="${B_MISS}HasIPv6 no longer collapses unknown into «has v6» — an unreadable probe could withdraw ::/0"$'\n'
grep -q 'func ParseUplinkProbe(out string) UplinkVerdict {' internal/headscale/ipv6_uplink.go \
  || B_MISS="${B_MISS}ParseUplinkProbe (B538) is gone"$'\n'
grep -q 'reason=noforwarding' "$PROBE" \
  || B_MISS="${B_MISS}the probe does not name forwarding as a reason"$'\n'
grep -q 'reason=nonat66' "$PROBE" \
  || B_MISS="${B_MISS}the probe does not name NAT66 as a reason — the operator's case would stay a shrug"$'\n'
grep -q 'reason=fw6' "$PROBE" || grep -q 'reason=noforward6' "$PROBE" \
  || B_MISS="${B_MISS}the probe does not name the ip6tables FORWARD chain"$'\n'
# B548 renegotiated this row: the monitor's local holding the raw verdict was renamed (it is a
# SAMPLE now, because a WINDOW decides — see check_b548). The invariant is unchanged and is what
# this row means: the monitor calls the EVIDENCE-returning probe (not the verdict-only one) and
# takes the raw answer out of that struct, so the per-piece evidence is never lost.
grep -q 'ev, perr := probeRelayUplinkEvidenceFn' "$MON" \
  || B_MISS="${B_MISS}the monitor still uses the verdict-only probe (the evidence would be lost)"$'\n'
grep -q 'sample := ev.Verdict' "$MON" \
  || B_MISS="${B_MISS}the monitor no longer reads the raw verdict out of the evidence struct"$'\n'
if [ -z "$B_MISS" ]; then ok "B: only a measured NO withdraws ::/0, and every NO names its missing piece"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: provisioning installs NAT66 -------------------------------------------------
C_MISS=""
grep -q 'const DefaultNAT6SourceCIDR = "fd7a:115c:a1e0::/48"' "$PROV" \
  || C_MISS="${C_MISS}the tailnet ULA range is not declared"$'\n'
grep -q 'ip6tables -t nat -C POSTROUTING -s ' "$PROV" \
  || C_MISS="${C_MISS}the NAT66 rule is not checked before it is added (a re-run would duplicate it)"$'\n'
grep -q 'ip6tables -t nat -A POSTROUTING -s ' "$PROV" \
  || C_MISS="${C_MISS}the provisioning script never ADDS the NAT66 rule — the feature would be a comment"$'\n'
check_at=$(grep -bo 'ip6tables -t nat -C POSTROUTING' "$PROV" | head -1 | cut -d: -f1)
add_at=$(grep -bo 'ip6tables -t nat -A POSTROUTING' "$PROV" | head -1 | cut -d: -f1)
if [ -n "$check_at" ] && [ -n "$add_at" ] && [ "$check_at" -gt "$add_at" ]; then
  C_MISS="${C_MISS}the NAT66 rule is added before it is checked"$'\n'
fi
grep -q 'ip6tables -A FORWARD -i tailscale0' "$PROV" \
  || C_MISS="${C_MISS}the v6 FORWARD ACCEPT rule is missing (docker hosts default that chain to DROP)"$'\n'
grep -q 'skipped-no-v6-uplink' "$PROV" \
  || C_MISS="${C_MISS}a v4-only relay is not handled explicitly — the v6 block would either fail it or run blind"$'\n'
grep -q 'cannot enable net.ipv6.conf.all.forwarding' "$PROV" \
  || C_MISS="${C_MISS}v6 forwarding is still written into a file with || true instead of being verified"$'\n'
if [ -z "$C_MISS" ]; then ok "C: provisioning adds idempotent NAT66 + v6 FORWARD, verifies forwarding, and skips a v4-only relay"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: the health probe asks the v6 questions --------------------------------------
D_MISS=""
for key in 'ip6_forward=' 'masq6=' 'forward6=' 'v6_addr='; do
  grep -qF "$key" "$HEALTH" || D_MISS="${D_MISS}the health script does not ask ${key}"$'\n'
done
grep -q 'Masq6      int' "$HEALTH" || D_MISS="${D_MISS}Health has no Masq6 field"$'\n'
grep -q 'HasV6Addr bool' "$HEALTH" || D_MISS="${D_MISS}Health has no HasV6Addr field — the verdict could not tell a v4-only relay from a broken one"$'\n'
grep -q 'case h.HasV6Addr:' "$HEALTH" \
  || D_MISS="${D_MISS}the verdict judges v6 on every relay instead of only those that have it"$'\n'
grep -q 'нет NAT66' "$HEALTH" \
  || D_MISS="${D_MISS}the verdict does not name NAT66 — the operator's symptom would stay unexplained"$'\n'
if grep -qE '(ip6tables|iptables) -[AI] ' "$HEALTH"; then
  D_MISS="${D_MISS}the health script mutates firewall state (it must stay read-only)"$'\n'
fi
if [ -z "$D_MISS" ]; then ok "D: the health probe reports the v6 facts and names NAT66 only on a relay that has v6"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: page, monitor, i18n, tracking ----------------------------------------------
E_MISS=""
grep -q 'headscale.UplinkEvidenceKey(r.Hostname)' "$PAGE" \
  || E_MISS="${E_MISS}the page does not read the stored evidence"$'\n'
# B545 renegotiated the page-data shape: the v6 facts moved into ONE `IPv6` value (three
# different questions, one struct) so the assertion follows the evidence to its new home
# instead of pinning a loose map key.
grep -qE '"IPv6":\s+ipv6,' "$PAGE" \
  || E_MISS="${E_MISS}the page data does not carry the v6 facts value"$'\n'
grep -q '{{range .IPv6.Evidence}}' "$TPL" \
  || E_MISS="${E_MISS}the template does not render the evidence"$'\n'
grep -q '{{.Detail}}' "$TPL" \
  || E_MISS="${E_MISS}the per-relay detail line is not rendered"$'\n'
grep -q 'headscale.UplinkEvidenceKey(r.Hostname)' "$MON" \
  || E_MISS="${E_MISS}the monitor does not persist the evidence under the shared key"$'\n'
grep -q 'func UplinkEvidenceKey(host string) string {' "$PROBE" \
  || E_MISS="${E_MISS}UplinkEvidenceKey is missing (writer and reader would drift)"$'\n'
for key in exit_nodes.health.no_ipv6_evidence_help; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_exit_nodes.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] || E_MISS="${E_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
for f in internal/headscale/ipv6_path_b544_test.go internal/exitnode/health_b544_test.go; do
  [ -f "$f" ] || E_MISS="${E_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || E_MISS="${E_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B544"' scripts/verify_pre_deploy.sh || E_MISS="${E_MISS}verify_pre_deploy.sh does not register B544"$'\n'
git ls-files --error-unmatch scripts/check_b544_ipv6_path_truth.sh >/dev/null 2>&1 \
  || E_MISS="${E_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B544\*\*' AGENTS.md || E_MISS="${E_MISS}AGENTS.md's block index carries no B544 line"$'\n'
if [ -z "$E_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/exitnode/ -run 'TestB544' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "E: the monitor persists the evidence, the page renders it, i18n pairs, tests tracked, catalog + index" ;;
      *) bad "E: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "E: go test -run TestB544 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"
fi

printf '\nB544: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
