#!/usr/bin/env bash
# check_b547_mtu_truth.sh — B547 (2026-12-01)
#
# «почему постоянно скачет emilia с online до degraded?» — and, one layer up, why phones on
# 4G hang on some sites. Measured on the live relay:
#
#   ping -6 -s 1408 (1456 bytes) → OK          ip -6 route get 2001:4860:4860::8888
#   ping -6 -s 1410 (1458 bytes) → FAIL           → ... mtu 1456
#   sysctl net.ipv4.tcp_mtu_probing = 0        karolina: path 1500, probing 1
#
# emilia's provider path is 1456 while the interface says 1500 and the kernel's MTU probing
# is off: every full-size segment is dropped upstream, only an ICMPv6 «packet too big» can
# teach the kernel, and when that PTB is rate-limited the TLS handshake stalls. That is the
# flapping verdict, and it is why a v6-first app on a phone dies inside a relay that looks
# healthy from every host-level check.
#
# The block does three things, and this contract guards each:
#
#   A. the relay's PATH MTU, probing and MSS-clamp state are MEASURED (read-only probe);
#   B. the black-hole combination is derived from those facts (not guessed);
#   C. provisioning enables TCP MTU probing and installs MSS clamping for both families;
#   D. the monitor's CONFIRMED v6 verdict now reaches the route apply, so a relay with a
#      broken v6 PATH stops advertising `::/0` and clients fall back to IPv4 instead of
#      black-holing v6-first apps.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
MTU=internal/headscale/mtu_b547.go
MON=internal/monitoring/exit_node_monitor.go
PROV=internal/exitnode/provision_b412.go
ROUTES=internal/headscale/routes.go
LADDER=internal/feature/exit_rules/relay_transport_tailnet_b310.go
SYNC=internal/feature/exit_rules/sync_routes.go
PAGE=internal/feature/admin/exit_nodes_page.go
TPL=internal/handlers/templates/admin/exit_nodes.html
for f in "$MTU" "$MON" "$PROV" "$ROUTES" "$LADDER" "$SYNC" "$PAGE" "$TPL"; do
  [ -f "$f" ] || { printf 'B547: cannot locate %s from %s\n' "$f" "$PWD" >&2; exit 2; }
done

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B547 — the relay's PATH MTU is measured, and a broken v6 path stops promising ::/0"

# --- A: the probe measures every fact, read-only ------------------------------------
A_MISS=""
for want in 'SKYGATE_MTU_DETAIL' '/sys/class/net/$ifc/mtu' 'net.ipv4.tcp_mtu_probing' \
            'ip -6 route get' 'TCPMSS' 'clamp4=' 'clamp6='; do
  grep -qF "$want" "$MTU" || A_MISS="${A_MISS}the MTU probe does not measure ${want}"$'\n'
done
q=$(grep -o "'" "$MTU" | wc -l | tr -d ' ')
# the file has TWO quotes per `sh -c '…'` wrapper (the command, and the doc comment's
# mention) — a nested quote would truncate the remote script, so pin the count of the
# command itself instead: exactly one sh -c wrapper.
if ! grep -qF "const MTUProbeCommand = \`sh -c '" "$MTU"; then
  A_MISS="${A_MISS}the probe command is not a single sh -c wrapper"$'\n'
fi
for forbidden in '-A POSTROUTING' '-I POSTROUTING' 'sysctl -w' 'ip link set'; do
  if grep -qF -- "$forbidden" "$MTU"; then
    A_MISS="${A_MISS}the probe MUTATES the relay ($forbidden) — it must stay read-only"$'\n'
  fi
done
grep -qF 'func ParseMTUEvidence(' "$MTU" || A_MISS="${A_MISS}ParseMTUEvidence is missing (the facts would be unreadable)"$'\n'
grep -qF 'func MTUEvidenceKey(host string) string {' "$MTU" || A_MISS="${A_MISS}MTUEvidenceKey is missing (writer and reader would drift)"$'\n'
if [ -z "$A_MISS" ]; then ok "A: the probe measures interface MTU, learned path MTU, TCP MTU probing and MSS clamps, read-only"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the risk is derived, all three halves required ------------------------------
B_MISS=""
grep -qF 'func (e MTUEvidence) BlackHoleRisk() bool {' "$MTU" \
  || B_MISS="${B_MISS}BlackHoleRisk is missing"$'\n'
grep -qF 'e.IFMTU > 0 && e.PMTU6 > 0 && e.PMTU6 < e.IFMTU && e.Probing != "1"' "$MTU" \
  || B_MISS="${B_MISS}the risk rule does not require all three facts (a reduced path is fine with probing on)"$'\n'
grep -qF 'func (e MTUEvidence) Describe() string {' "$MTU" \
  || B_MISS="${B_MISS}Describe is missing (the page would print the raw marker)"$'\n'
if [ -z "$B_MISS" ]; then ok "B: the black-hole risk requires path<interface AND probing off; a reduced path alone is not accused"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: provisioning fixes new relays ------------------------------------------------
C_MISS=""
grep -qF 'net.ipv4.tcp_mtu_probing = 1' "$PROV" \
  || C_MISS="${C_MISS}the sysctl file does not enable TCP MTU probing"$'\n'
grep -qF 'iptables -t mangle -C FORWARD -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu' "$PROV" \
  || C_MISS="${C_MISS}no idempotent v4 MSS clamp (checked before added)"$'\n'
grep -qF 'ip6tables -t mangle -C FORWARD -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu' "$PROV" \
  || C_MISS="${C_MISS}no idempotent v6 MSS clamp"$'\n'
# ordering: the -C check must come before the -A add in the same command line
c_at=$(grep -bo 'iptables -t mangle -C FORWARD' "$PROV" | head -1 | cut -d: -f1)
a_at=$(grep -bo 'iptables -t mangle -A FORWARD' "$PROV" | head -1 | cut -d: -f1)
if [ -n "$c_at" ] && [ -n "$a_at" ] && [ "$c_at" -gt "$a_at" ]; then
  C_MISS="${C_MISS}the v4 clamp is added before it is checked"$'\n'
fi
if [ -z "$C_MISS" ]; then ok "C: provisioning enables TCP MTU probing and installs idempotent MSS clamps for v4 and v6"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: the confirmed verdict reaches the route apply --------------------------------
D_MISS=""
grep -qF 'func ExitServerIPv6Uplink(d *sql.DB, hostname string) int {' internal/db/exit_servers.go \
  || D_MISS="${D_MISS}db.ExitServerIPv6Uplink is missing (the sync has no verdict to read)"$'\n'
grep -qF 'withholdV6 := db.ExitServerIPv6Uplink(d, node) == db.RelayIPv6No' "$SYNC" \
  || D_MISS="${D_MISS}the sync does not read the confirmed verdict"$'\n'
grep -qF 'func (c *Client) SetAdvertisedRoutesWithVerdict(' "$ROUTES" \
  || D_MISS="${D_MISS}SetAdvertisedRoutesWithVerdict is missing"$'\n'
grep -qF 'hasIPv6 = false' "$ROUTES" \
  || D_MISS="${D_MISS}the withholdV6 input never clears hasIPv6 — ::/0 would still be advertised"$'\n'
grep -qF 'applyRoutesOverSSHLadderVerdict(hs, node, approveRoutes' "$SYNC" \
  || D_MISS="${D_MISS}the SSH ladder does not receive the verdict"$'\n'
grep -qF 'hs.ApplyRoutesLocallyWithVerdict(kept, relayAcceptRoutesSetting(), withholdV6)' "$SYNC" \
  || D_MISS="${D_MISS}the local apply does not receive the verdict"$'\n'
if [ -z "$D_MISS" ]; then ok "D: a relay with a CONFIRMED broken v6 path stops advertising ::/0 (both transports)"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: the facts reach the page -----------------------------------------------------
E_MISS=""
grep -qF 'headscale.UplinkEvidenceKey(r.Hostname)' "$PAGE" || E_MISS="${E_MISS}the page stopped reading the v6 evidence"$'\n'
grep -qF 'headscale.MTUEvidenceKey(r.Hostname)' "$PAGE" \
  || E_MISS="${E_MISS}the page does not read the MTU evidence"$'\n'
grep -qF 'MTURiskCount' "$PAGE" || E_MISS="${E_MISS}the page data has no MTU risk count"$'\n'
grep -qF '{{if .IPv6.MTURiskCount}}' "$TPL" \
  || E_MISS="${E_MISS}the template does not render the MTU banner"$'\n'
grep -qF '{{range .IPv6.MTU}}' "$TPL" \
  || E_MISS="${E_MISS}the MTU banner does not name the relays"$'\n'
for key in exit_nodes.health.mtu_risk_banner exit_nodes.health.mtu_risk_banner_help; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_exit_nodes.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] || E_MISS="${E_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
if [ -z "$E_MISS" ]; then ok "E: the page names the relay at risk with its measured facts, RU+EN"
else while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"; fi

# --- F: tests, registration, index ---------------------------------------------------
F_MISS=""
for f in internal/headscale/mtu_b547_test.go internal/monitoring/exit_verdict_b547_test.go \
         internal/feature/admin/exit_nodes_b547_test.go internal/handlers/exit_nodes_render_b547_test.go; do
  [ -f "$f" ] || F_MISS="${F_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || F_MISS="${F_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B547"' scripts/verify_pre_deploy.sh || F_MISS="${F_MISS}verify_pre_deploy.sh does not register B547"$'\n'
git ls-files --error-unmatch scripts/check_b547_mtu_truth.sh >/dev/null 2>&1 \
  || F_MISS="${F_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B547\*\*' AGENTS.md || F_MISS="${F_MISS}AGENTS.md's block index carries no B547 line"$'\n'
if [ -z "$F_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/monitoring/ ./internal/feature/admin/ -run 'TestB547' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "F: the MTU/verdict tests exist and run; catalog + index" ;;
      *) bad "F: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "F: go test -run TestB547 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "F: $l"; done <<< "$F_MISS"
fi

printf '\nB547: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
