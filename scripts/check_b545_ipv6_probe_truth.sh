#!/usr/bin/env bash
# check_b545_ipv6_probe_truth.sh — B545 (2026-12-01)
#
# THE REPORT: «три из четырёх exit node degraded, но при этом они вроде в сети и передают
# данные». Measured on the real relays with B544's own probe: three answered
#
#     SKYGATE_UPLINK_V6_DETAIL addr=1 route=1 fwd=1 nat=0 fw6=1 dial=1
#     SKYGATE_UPLINK_V6=no reason=nonat66
#
# while `ip6tables -t nat` showed a MASQUERADE rule with live counters (194K packets /
# 23 MB on the busiest relay) one jump deeper — in Tailscale's own ts-postrouting:
#
#     -A POSTROUTING -j ts-postrouting
#     -A ts-postrouting -m mark --mark 0x40000/0xff0000 -j MASQUERADE
#
# So B544 asked the wrong question. It grepped the DIRECT rules of POSTROUTING and read
# «нет правила» as «нет NAT66». The host was translating; the page called it broken.
#
# The block has two halves, and this contract guards BOTH, because fixing one alone makes
# the page lie in the other direction:
#
#   A. the probe ships the nat TABLE and Go judges reachability + source range, instead of
#      a one-line grep; the dial gets a second attempt; the answer stays read-only;
#   B. an ADVERTISED ::/0 that headscale never approved is its own degraded reason (no
#      client receives the route), and «nobody measured» is surfaced as its own sentence
#      instead of reading as healthy.
#
# The rows are grep-level by design (the project's contract style); the behaviour itself is
# proven by Go tests named TestB545, which row E runs.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
PROBE=internal/headscale/ipv6_path_b544.go
MON=internal/monitoring/exit_node_monitor.go
PAGE=internal/feature/admin/exit_nodes_page.go
TPL=internal/handlers/templates/admin/exit_nodes.html
HEALTH=internal/exitnode/health_b417_1.go
[ -f "$PROBE" ] && [ -f "$MON" ] && [ -f "$PAGE" ] && [ -f "$TPL" ] || {
  printf 'B545: cannot locate the IPv6 path sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B545 — a NAT66 rule in a jumped chain is NAT66, and an unapproved ::/0 is not healthy"

# --- A: the probe ships the TABLE, not a one-line verdict ---------------------------
A_MISS=""
grep -qF 'ip6tables -t nat -S 2>/dev/null' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not read the WHOLE nat table (a direct-POSTROUTING grep is the B544 bug)"$'\n'
grep -qF 'UplinkNAT6Marker' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not ship the rules (a boolean cannot be judged for reachability and source)"$'\n'
grep -qF 'SKYGATE_UPLINK_V6_NAT6=' "$PROBE" \
  || A_MISS="${A_MISS}the NAT6 marker line is missing from the probe command"$'\n'
if grep -qF 'ip6tables -t nat -S POSTROUTING' "$PROBE"; then
  A_MISS="${A_MISS}the probe still greps ONLY the direct POSTROUTING rules — Tailscale's ts-postrouting rule is invisible to that"$'\n'
fi
# B546 renegotiated this row: the dial no longer tries a fixed second target but a set of
# INDEPENDENT v6 networks (measured: an ~11-sample window failed every attempt at two
# targets while others answered). The requirement — «do not accuse the relay on one
# sample» — is stronger now, so the assertion follows it.
grep -qF 'for u in' "$PROBE" \
  || A_MISS="${A_MISS}the v6 dial has no independent-target loop (one fixed target's routing must not decide the verdict)"$'\n'
for target in '2606:4700:4700::1111' '2001:4860:4860::8888' 'ipv6.google.com'; do
  grep -qF "$target" "$PROBE" || A_MISS="${A_MISS}the v6 dial does not try ${target}"$'\n'
done
grep -qF 'const TailnetV6SourceCIDR = "fd7a:115c:a1e0::/48"' "$PROBE" \
  || A_MISS="${A_MISS}the tailnet source range is not declared — «any MASQUERADE» would count for traffic it cannot carry"$'\n'
for forbidden in '-A POSTROUTING' '-I POSTROUTING' 'sysctl -w'; do
  if grep -qF -- "$forbidden" "$PROBE"; then
    A_MISS="${A_MISS}the probe MUTATES the relay ($forbidden) — it must stay read-only"$'\n'
  fi
done
if [ -z "$A_MISS" ]; then ok "A: the probe ships the nat table + the tailnet range and retries the dial, read-only"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: reachability + source range are judged in Go --------------------------------
B_MISS=""
for fn in 'func nat6CoversTailnet(' 'func nat6ReachableFromPostrouting(' \
          'func nat6RuleCoversTailnet(' 'func verdictFromPieces(' 'func hasAllPathPieces('; do
  grep -qF "$fn" "$PROBE" || B_MISS="${B_MISS}missing judge: ${fn}"$'\n'
done
grep -qF 'reachable := map[string]bool{"POSTROUTING": true}' "$PROBE" \
  || B_MISS="${B_MISS}a rule in a chain POSTROUTING cannot reach is counted — «есть правило где-то» would be a green light"$'\n'
grep -qF 'func (e UplinkEvidence) reconcileNAT6() UplinkEvidence {' "$PROBE" \
  || B_MISS="${B_MISS}the reconciliation step is gone (the shell's grep would be the only judge again)"$'\n'
grep -qF 'if e.Detail == "" {' "$PROBE" \
  || B_MISS="${B_MISS}an answer without the detail line no longer falls back to the shell verdict (old relays would break)"$'\n'
grep -qF 'case len(e.NAT6Rules) > 0 && e.Pieces[PathNAT66] == 1:' "$PROBE" \
  || B_MISS="${B_MISS}a missing rule list can downgrade the nat piece — «could not read» must not become «no NAT66»"$'\n'
grep -qF 'func (v UplinkVerdict) HasIPv6() bool { return v != UplinkNo }' internal/headscale/ipv6_uplink.go \
  || B_MISS="${B_MISS}the B538 safety rule is gone: unknown must never withdraw ::/0"$'\n'
if [ -z "$B_MISS" ]; then ok "B: reachable + source-covering rules decide NAT66, and an unreadable answer accuses nobody"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: an advertised ::/0 that is not approved is degraded ------------------------
C_MISS=""
grep -qF 'approvedV6Base := false' "$MON" \
  || C_MISS="${C_MISS}the monitor does not read the approved ::/0 state"$'\n'
grep -qF 'v6Unapproved := advertisesV6Base && !approvedV6Base' "$MON" \
  || C_MISS="${C_MISS}the unapproved-v6 case is not derived (advertised AND not approved)"$'\n'
grep -qF 'case v6Unapproved:' "$MON" \
  || C_MISS="${C_MISS}the unapproved-v6 case has no state — the relay reads healthy while clients get no v6"$'\n'
# The case must be about the ADVERTISED route, not about the probe: a v4-only relay that
# advertises no ::/0 promises nothing and must not be judged.
grep -qF 'if !n.AdvertisesV6Default {' "$PAGE" \
  || C_MISS="${C_MISS}the page judges relays that advertise no ::/0 — a v4-only host would sit degraded for a route it never offered"$'\n'
if [ -z "$C_MISS" ]; then ok "C: advertised-but-unapproved ::/0 is degraded; a relay that promises nothing is not judged"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: the page says the three different things -----------------------------------
D_MISS=""
grep -qF 'type ipv6Facts struct {' "$PAGE" \
  || D_MISS="${D_MISS}the page has no single v6 facts value (each fact would be another loose key)"$'\n'
for field in 'NoCount' 'UnapprovedCount' 'UnmeasuredCount' 'Evidence' 'UnapprovedHosts' 'UnmeasuredHosts'; do
  grep -qF "$field" "$PAGE" || D_MISS="${D_MISS}ipv6Facts has no ${field}"$'\n'
done
grep -qF 'func buildIPv6Facts(' "$PAGE" \
  || D_MISS="${D_MISS}the facts are not computed by a pure helper (they would be untestable)"$'\n'
grep -qF '"IPv6":' "$PAGE" || D_MISS="${D_MISS}the page data does not carry the v6 facts value"$'\n'
for key in exit_nodes.health.v6_unapproved_banner exit_nodes.health.v6_unapproved_banner_help \
           exit_nodes.health.v6_unmeasured_banner exit_nodes.health.v6_unmeasured_banner_help \
           exit_nodes.health.v6_not_approved exit_nodes.health.v6_not_approved_tip; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_exit_nodes.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] || D_MISS="${D_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
grep -qF '{{range .IPv6.UnapprovedHosts}}' "$TPL" \
  || D_MISS="${D_MISS}the unapproved banner does not name the relays (the operator cannot act on a count alone)"$'\n'
grep -qF '{{range .IPv6.UnmeasuredHosts}}' "$TPL" \
  || D_MISS="${D_MISS}the unmeasured sentence does not name the relays"$'\n'
grep -qF '{{if and .AdvertisesV6Default (not .ApprovedV6Default)}}' "$TPL" \
  || D_MISS="${D_MISS}the row does not mark a relay whose ::/0 is unapproved"$'\n'
# B435.1/B410 discipline: this block must not add a table outside a wrapper.
if grep -qF '{{template "admin-exit-nodes-ipv6"}}' "$TPL"; then
  D_MISS="${D_MISS}unexpected partial call (update this row if the block was split)"$'\n'
fi
if [ -z "$D_MISS" ]; then ok "D: the page names «host has none», «route not approved» and «not measured», RU+EN, no new table"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: health script + tests + registration + index -------------------------------
E_MISS=""
grep -qF "ip6tables -t nat -S 2>/dev/null | grep -cE -- '-j (MASQUERADE|SNAT)'" "$HEALTH" \
  || E_MISS="${E_MISS}the health script still counts only direct POSTROUTING rules (same false negative as the probe)"$'\n'
for f in internal/headscale/ipv6_path_b545_test.go internal/monitoring/exit_node_monitor_b545_test.go \
         internal/feature/admin/exit_nodes_b545_test.go internal/handlers/exit_nodes_render_b545_test.go; do
  [ -f "$f" ] || E_MISS="${E_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || E_MISS="${E_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B545"' scripts/verify_pre_deploy.sh || E_MISS="${E_MISS}verify_pre_deploy.sh does not register B545"$'\n'
git ls-files --error-unmatch scripts/check_b545_ipv6_probe_truth.sh >/dev/null 2>&1 \
  || E_MISS="${E_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B545\*\*' AGENTS.md || E_MISS="${E_MISS}AGENTS.md's block index carries no B545 line"$'\n'
if [ -z "$E_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/monitoring/ ./internal/feature/admin/ ./internal/handlers/ -run 'TestB545' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "E: the health script judges the whole nat table; four test files tracked; TestB545 runs; catalog + index" ;;
      *) bad "E: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "E: go test -run TestB545 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"
fi

printf '\nB545: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
