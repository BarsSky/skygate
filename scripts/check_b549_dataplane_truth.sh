#!/usr/bin/env bash
# check_b549_dataplane_truth.sh — B549 (2026-12-05)
#
# THE REPORT: «до сегодня всё работало — что такого поменялось, может истёк ключ?»
# The phone `skybars-1` worked for weeks and then stopped routing anything through
# an exit node. Measured on the live install:
#
#	узел в control plane           online (и в панели, и в headscale)
#	ACL                            autogroup:internet без via → любой релей разрешён
#	все четыре релея               healthy, 0.0.0.0/0 одобрен
#	`tailscale ping 100.64.0.10`   pong … (122ms)          ← DISCO, туннель не нужен
#	`ping -c 5 100.64.0.10`        5 отправлено, 0 получено
#	peer rx / tx                   0 / 3588 байт
#	peer LastHandshake             0001-01-01T00:00:00Z     ← НИКОГДА
#
# Root cause was outside skygate (headscale 0.29.7 отдавал клиенту Tailscale 1.106
# неверную per-peer capability version → гибридный WireGuard handshake не
# завершался; исправлено в headscale 0.29.8). The PRODUCT defect is that nothing in
# skygate could SAY that: every page answered «online» from the CONTROL plane, and
# no page mentioned the DATA plane — the only thing that carries traffic through an
# exit node. A device could be green everywhere and ship zero bytes.
#
# This block makes the distinction visible where the operator looks:
#
#	A. one classifier: ok / stale / never / offline, with «never» meaning ONLINE
#	   and no completed handshake ever — the state that was invisible;
#	B. the reader actually parses the data-plane fields from
#	   `tailscale status --json` (a rename would silently turn every verdict into
#	   «never», or worse into «ok»);
#	C. /admin/devices shows it: a badge next to the control-plane state and a banner
#	   naming the devices whose tunnel never came up; both RU+EN;
#	D. an unreadable status accuses nobody (B538's rule, applied to the data plane),
#	   and the tests exist and run.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
DP=internal/cluster/dataplane_b549.go
DISC=internal/cluster/discovery.go
ADMIN=internal/feature/admin/devices_dataplane_b549.go
HANDLER=internal/feature/admin/devices.go
TPL=internal/handlers/templates/admin/devices.html
for f in "$DP" "$DISC" "$ADMIN" "$HANDLER" "$TPL" scripts/verify_pre_deploy.sh AGENTS.md; do
  [ -f "$f" ] || { printf 'B549: cannot locate %s from %s\n' "$f" "$PWD" >&2; exit 2; }
done

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B549 — the data plane is measured, not assumed from «online»"

# --- A: one classifier, four states, one meaning ------------------------------------
A_MISS=""
for want in 'DataPlaneOK DataPlaneState = "ok"' 'DataPlaneStale DataPlaneState = "stale"' \
            'DataPlaneNever DataPlaneState = "never"' 'DataPlaneOffline DataPlaneState = "offline"'; do
  grep -qF "$want" "$DP" || A_MISS="${A_MISS}the classifier does not declare ${want%% *}"$'\n'
done
grep -qF 'const DataPlaneStaleAfter = 15 * time.Minute' "$DP" \
  || A_MISS="${A_MISS}the stale threshold is not named/named once"$'\n'
grep -qF 'func ClassifyPeerDataPlane(' "$DP" \
  || A_MISS="${A_MISS}ClassifyPeerDataPlane is missing — the page would classify inline"$'\n'
grep -qF 'func BuildDataPlaneSnapshot(' "$DP" \
  || A_MISS="${A_MISS}BuildDataPlaneSnapshot is missing (no per-IP view for the table)"$'\n'
grep -qF 'func NeverConnectedHosts(' "$DP" \
  || A_MISS="${A_MISS}NeverConnectedHosts is missing — the banner would re-decide «never» on its own"$'\n'
grep -qF 'func (s DataPlaneState) Healthy() bool { return s == DataPlaneOK }' "$DP" \
  || A_MISS="${A_MISS}Healthy() no longer means «ok» — a never-connected device could read as healthy"$'\n'
# The order is the semantics: offline first, then never, then stale.
if ! grep -qF 'case !p.Online:' "$DP"; then
  A_MISS="${A_MISS}the classifier does not put «offline» first (an offline node must not be accused)"$'\n'
fi
if [ -z "$A_MISS" ]; then ok "A: one classifier (ok/stale/never/offline), «never» = online with no handshake ever, and only «ok» is healthy"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the reader parses what the classifier needs ---------------------------------
B_MISS=""
for field in 'LastHandshake' 'RxBytes' 'TxBytes' 'CurAddr' 'Relay' 'ExitNodeOption'; do
  grep -qF "\"$field\"" "$DISC" \
    || B_MISS="${B_MISS}tailscale status JSON field ${field} is not parsed — the verdict would degrade silently"$'\n'
  grep -qF "${field}:" "$DISC" \
    || B_MISS="${B_MISS}TailscalePeer does not carry ${field} through to the classifier"$'\n'
done
grep -qF 'time.Parse(time.RFC3339Nano, p.LastHandshake)' "$DISC" \
  || B_MISS="${B_MISS}the handshake timestamp is not parsed as RFC3339Nano"$'\n'
# A broken timestamp must read as «never», never as «ok» (the test pins the behaviour).
grep -qF 'if hs.IsZero() {' "$DISC" \
  || B_MISS="${B_MISS}an unparsable timestamp is not explicitly mapped to the zero time"$'\n'
if [ -z "$B_MISS" ]; then ok "B: the status reader parses handshake/counters/path, and a broken timestamp maps to the zero time"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: the page shows it (badge + banner), RU+EN -----------------------------------
C_MISS=""
grep -qF 'func adminDataPlane(' "$ADMIN" \
  || C_MISS="${C_MISS}adminDataPlane is missing"$'\n'
grep -qF 'B549 data-plane state unavailable' "$ADMIN" \
  || C_MISS="${C_MISS}an unreadable status is silent — the page must say it rendered without the column"$'\n'
grep -qF 'func uniqueFoldHosts(' "$ADMIN" \
  || C_MISS="${C_MISS}uniqueFoldHosts is missing (one phone with two registrations would multiply the banner)"$'\n'
grep -qF 'func deadRulesByHostname(' "$ADMIN" \
  || C_MISS="${C_MISS}deadRulesByHostname is missing (the B525-budgeted handler must not grow)"$'\n'
grep -qF 'dataPlaneByIP, dataPlaneNever := adminDataPlane(r.Context())' "$HANDLER" \
  || C_MISS="${C_MISS}GetAdminDevices does not read the data plane"$'\n'
grep -qF '"DataPlaneByIP":          dataPlaneByIP' "$HANDLER" \
  || C_MISS="${C_MISS}the page data has no DataPlaneByIP key"$'\n'
grep -qF '"DataPlaneNever":         dataPlaneNever' "$HANDLER" \
  || C_MISS="${C_MISS}the page data has no DataPlaneNever key"$'\n'
grep -qF 'devices.dataplane_never' "$TPL" \
  || C_MISS="${C_MISS}the row badge for «never» is not rendered"$'\n'
grep -qF '{{if .DataPlaneNever}}' "$TPL" \
  || C_MISS="${C_MISS}the page banner is not rendered"$'\n'
for key in devices.dataplane_never devices.dataplane_never_help devices.dataplane_stale \
           devices.dataplane_stale_help devices.dataplane_banner devices.dataplane_banner_help; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_my.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] || C_MISS="${C_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
if [ -z "$C_MISS" ]; then ok "C: /admin/devices marks «online but no tunnel», banners the names, and every sentence exists in RU and EN"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: tests, registration, index, docs --------------------------------------------
D_MISS=""
for f in internal/cluster/dataplane_b549_test.go internal/feature/admin/devices_dataplane_b549_test.go \
         internal/handlers/devices_render_b549_test.go; do
  [ -f "$f" ] || D_MISS="${D_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || D_MISS="${D_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B549"' scripts/verify_pre_deploy.sh || D_MISS="${D_MISS}verify_pre_deploy.sh does not register B549"$'\n'
git ls-files --error-unmatch scripts/check_b549_dataplane_truth.sh >/dev/null 2>&1 \
  || D_MISS="${D_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B549\*\*' AGENTS.md || D_MISS="${D_MISS}AGENTS.md's block index carries no B549 line"$'\n'
grep -q 'B549' docs/LESSONS.md || D_MISS="${D_MISS}docs/LESSONS.md carries no B549 entry"$'\n'
grep -q 'B549' docs/ROADMAP.md || D_MISS="${D_MISS}docs/ROADMAP.md has no B549 line"$'\n'
if [ -z "$D_MISS" ]; then
  if OUT=$(go test ./internal/cluster/ ./internal/feature/admin/ ./internal/handlers/ -run 'TestB549' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "D: the classifier, the reader, the page and its render tests exist and run; catalog + index + docs" ;;
      *) bad "D: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "D: go test -run TestB549 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"
fi

printf '\nB549: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
