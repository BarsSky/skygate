#!/usr/bin/env bash
# check_b543_native_door_truth.sh
#
# 2026-11-30 (B543) — two operator requests about /admin/headscale:
#
#   «что с нативной версией перезапуска для vps (где sudo не требуется) и проверкой... стоит
#    этот механизм сделать отслеживаемым, потому что позволит ориентироваться если обновление
#    пройдёт не от skygate»
#
# WHY (measured in the code). The native no-sudo door IS the root-owned applier (B533): one
# install as root, then the panel never needs sudo — that is exactly the VPS case. But «armed»
# meant "two files exist", and three silent failures hide behind that:
#   1. the path unit is present but NOT enabled/active (the installer swallows
#      `systemctl enable --now … || true`), so the request is staged and never fired;
#   2. PathExists= names a DIFFERENT directory than the one the panel writes to
#      (SKYGATE_UPDATE_DIR vs SKYGATE_UPDATE_STATE_PATH vs the default);
#   3. the applier reads its own update dir from /etc/skygate/service-helper.conf.
# In each of them the page said «помощник установлен», the restart answered «запрос отправлен»,
# and nothing happened. And the version: the panel DETECTED it (B297) and DECLARED it (B542),
# but could not answer «когда версия изменилась и с какой на какую» — so an upgrade done from a
# shell wore exactly the face of a version that never moved.
#
# WHAT IT PINS
#   A. the native door is VERIFIED, with one verdict per missing piece (applier / unit /
#      inactive / dir mismatch) and NOT-APPLICABLE outside systemd;
#   B. the verdict decides the capability: an inactive path unit does NOT open the restart
#      button, and the page names the missing piece plus the measured evidence;
#   C. installing from the page RE-MEASURES the door instead of trusting the exit code;
#   D. the detected version is TRACKED: a change writes an audit row with from→to and is
#      rendered as a line on the page;
#   E. i18n pairs, executable tests, catalog registration, AGENTS index.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
STATUS=internal/headscale/service_helper_status_b543.go
CAPS=internal/headscale/service_restart_b542.go
TRACK=internal/feature/admin/headscale_version_track_b543.go
VIEW=internal/feature/admin/headscale.go
TPL=internal/handlers/templates/admin/headscale.html
[ -f "$STATUS" ] && [ -f "$TRACK" ] && [ -f "$TPL" ] || {
  printf 'B543: cannot locate the native-door sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B543 — the native no-sudo door is verified, and the headscale version is tracked"

# --- A: one verdict per missing piece ------------------------------------------------------------
A_MISS=""
for v in ok applier_missing unit_missing unit_inactive dir_mismatch not_applicable; do
  grep -q "HelperVerdict = \"${v}\"" "$STATUS" \
    || A_MISS="${A_MISS}the verdict list lost ${v}"$'\n'
done
grep -q 'func CheckServiceHelper(ctx context.Context, manager string) ServiceHelperStatus {' "$STATUS" \
  || A_MISS="${A_MISS}CheckServiceHelper is missing — «armed» would mean «two files exist» again"$'\n'
grep -q 'func unitWatchedDir(unit string) string {' "$STATUS" \
  || A_MISS="${A_MISS}the PathExists parser is missing — a directory mismatch could not be detected"$'\n'
grep -q 'c.UnitState(ctx, filepath.Base(c.PathUnit))' "$STATUS" \
  || A_MISS="${A_MISS}the unit's enabled/active state is not measured (a present but inactive unit stages requests nobody fires)"$'\n'
grep -q 'watched := path.Clean(filepath.ToSlash(st.WatchedDir))' "$STATUS" \
  || A_MISS="${A_MISS}the watched directory is not compared with the panel's"$'\n'
if [ -z "$A_MISS" ]; then ok "A: the door is measured piece by piece, with one verdict per failure"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the verdict decides the capability --------------------------------------------------------
B_MISS=""
grep -q 'help := CheckServiceHelper(ctx, manager)' "$CAPS" \
  || B_MISS="${B_MISS}MeasureRestartCaps does not verify the door"$'\n'
grep -q 'HelperArmed:  help.Healthy(),' "$CAPS" \
  || B_MISS="${B_MISS}the helper rung is not opened from the VERDICT"$'\n'
grep -q 'v.HelperVerdictKey = "headscale_service.helper_verdict_" + v.HelperVerdict' "$VIEW" \
  || B_MISS="${B_MISS}the page never names the missing piece"$'\n'
grep -q '{{t .HelperVerdictKey}}' "$TPL" \
  || B_MISS="${B_MISS}the verdict key is not rendered"$'\n'
grep -q '{{.HelperDetail}}' "$TPL" \
  || B_MISS="${B_MISS}the measured evidence is not rendered"$'\n'
if [ -z "$B_MISS" ]; then ok "B: a broken door does not open the button, and the page names the piece plus its evidence"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: install re-measures ----------------------------------------------------------------------
C_MISS=""
grep -q 'after := headscale.CheckServiceHelper(ctx, v.Facts.Manager)' "$VIEW" \
  || C_MISS="${C_MISS}the install handler trusts its exit code instead of re-measuring the door"$'\n'
grep -q 'verdict="+string(after.Verdict)' "$VIEW" \
  || C_MISS="${C_MISS}the install audit does not record the verdict"$'\n'
grep -q 'if !after.Healthy() {' "$VIEW" \
  || C_MISS="${C_MISS}a successful installer run is reported as success without checking the door"$'\n'
if [ -z "$C_MISS" ]; then ok "C: installing from the page re-measures the door and audits the verdict"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: the version is tracked -------------------------------------------------------------------
D_MISS=""
grep -q 'headscale.version_changed' "$TRACK" \
  || D_MISS="${D_MISS}the version change has no audit row"$'\n'
grep -q 'from="+prev+" to="+detected' "$TRACK" \
  || D_MISS="${D_MISS}the audit row does not carry from→to"$'\n'
grep -q 'CHANGE OBSERVED' "$TRACK" \
  || D_MISS="${D_MISS}the change is not logged (an out-of-band upgrade leaves no trace in the journal)"$'\n'
grep -q 'func VersionChangeLine(' "$TRACK" \
  || D_MISS="${D_MISS}the pure line builder is missing"$'\n'
grep -q 'versionChange := s.trackVersion(version.Detected)' "$VIEW" \
  || D_MISS="${D_MISS}the page render never records the detected version"$'\n'
grep -q 'VersionChangeText' "$VIEW" \
  || D_MISS="${D_MISS}the page data does not carry the change line"$'\n'
grep -q '{{.VersionChangeText}}' "$TPL" \
  || D_MISS="${D_MISS}the change line is not rendered"$'\n'
grep -q '{{tf "headscale_admin.version_seen_since"' "$TPL" \
  || D_MISS="${D_MISS}the «версия не менялась с …» hint is missing (the page then cannot date the last observation)"$'\n'
if [ -z "$D_MISS" ]; then ok "D: a changed version is audited (from→to), logged, and rendered with the date of the last observation"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: i18n pairs, tests, bookkeeping ------------------------------------------------------------
E_MISS=""
for key in headscale_service.helper_verdict_applier_missing \
           headscale_service.helper_verdict_unit_missing \
           headscale_service.helper_verdict_unit_inactive \
           headscale_service.helper_verdict_dir_mismatch \
           headscale_admin.version_changed_line headscale_admin.version_seen_since; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_admin.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] \
    || E_MISS="${E_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
for f in internal/headscale/service_helper_status_b543_test.go \
         internal/feature/admin/headscale_version_track_b543_test.go \
         internal/handlers/headscale_page_render_b543_test.go; do
  [ -f "$f" ] || E_MISS="${E_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || E_MISS="${E_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B543"' scripts/verify_pre_deploy.sh || E_MISS="${E_MISS}verify_pre_deploy.sh does not register B543"$'\n'
git ls-files --error-unmatch scripts/check_b543_native_door_truth.sh >/dev/null 2>&1 \
  || E_MISS="${E_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B543\*\*' AGENTS.md || E_MISS="${E_MISS}AGENTS.md's block index carries no B543 line"$'\n'
if [ -z "$E_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/feature/admin/ ./internal/handlers/ -run 'TestB543' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "E: 6 i18n keys in both catalogues, three tracked test files, catalog + index, every TestB543 green" ;;
      *) bad "E: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "E: go test -run TestB543 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"
fi

printf '\nB543: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
