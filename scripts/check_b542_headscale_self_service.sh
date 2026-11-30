#!/usr/bin/env bash
# check_b542_headscale_self_service.sh
#
# 2026-11-29 (B542) — two operator requests for /admin/headscale:
#
#   «добавить бы возможность устанавливать сервис перезапуска со страницы как нативно так и в
#    докере (зачастую на VPS и в докере sudo отсутствует) если же запущено с ограничением то явно
#    выдавать уведомление и предлагать настроить вручную, а также сделать наконец авто выставление
#    версии headscale»
#
# WHY (measured in the code). The restart button had ONE door: the root-owned
# skygate-service.path applier (B533). A DOCKER install does not have and does not need that
# door — the panel sits beside headscale, `docker-cli` is in the image and docker-compose
# mounts /var/run/docker.sock (the same mount the headscale CLI path has used since v1.0) —
# yet the page read «Кнопка недоступна: привилегированный помощник не установлен» and offered
# nothing at all. A native install without the helper had no door either and no instruction.
# And the version DECLARATION was the last manual number: it lived in `.env`, which docker
# freezes at container CREATION (changing it needs --force-recreate — the trap B296 removed
# for the probe host), while the page kept saying «не задана» whenever a probe could not
# answer, even though it had a truthful last-known version a minute earlier.
#
# WHAT IT PINS
#   A. the restart ladder is MEASURED and ordered: applier → docker socket → root direct →
#      installable → nothing, and the page names the door it will use;
#   B. the docker door actually restarts the container (CLI, with the socket API as the
#      fallback) and refuses an empty container name instead of asking the daemon about one;
#   C. installing the helper FROM THE PAGE: the privilege question is answered BEFORE the
#      script lookup (a refusal must never read as "file missing"), root and passwordless
#      sudo are the only two rungs, and every outcome is audited;
#   D. a restricted install tells the operator WHY and hands over the exact command —
#      «предлагать настроить вручную» — and does NOT render an install button it cannot honour;
#   E. the version DECLARATION is resolved env → manual → auto, the AUTO value is written by
#      the panel itself (so no .env edit is needed, which matters in docker) and the operator's
#      own value is never overwritten;
#   F. i18n pairs, executable render tests, catalog registration, AGENTS index.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
RESTART=internal/headscale/service_restart_b542.go
PINFILE=internal/headscale_version/version_pin_b542.go
VIEW=internal/feature/admin/headscale.go
TPL=internal/handlers/templates/admin/headscale.html
[ -f "$RESTART" ] && [ -f "$PINFILE" ] && [ -f "$TPL" ] || {
  printf 'B542: cannot locate the headscale self-service sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B542 — /admin/headscale can restart headscale on THIS install, and the version sets itself"

# --- A: the ladder is measured and ordered -------------------------------------------------------
A_MISS=""
for mode in RestartViaHelper RestartViaDocker RestartViaDirect RestartViaInstall RestartNone; do
  grep -q "	${mode} RestartMode = " "$RESTART" \
    || A_MISS="${A_MISS}the ladder lost the ${mode} rung"$'\n'
done
grep -q 'func (c RestartCaps) Mode() RestartMode {' "$RESTART" \
  || A_MISS="${A_MISS}the ladder is not a pure function of the measured caps"$'\n'
grep -q 'if c.HelperArmed {' "$RESTART" \
  || A_MISS="${A_MISS}the applier no longer outranks the other doors"$'\n'
grep -q 'if c.DockerReachable && c.Container != "" && c.Manager == "docker" {' "$RESTART" \
  || A_MISS="${A_MISS}the docker door is not gated on BOTH reachability and a container name"$'\n'
grep -q 'func MeasureRestartCaps(ctx context.Context, manager, container string) RestartCaps {' "$RESTART" \
  || A_MISS="${A_MISS}MeasureRestartCaps is missing — the ladder would be assumed again"$'\n'
grep -q 'f.Restart = MeasureRestartCaps(ctx, f.Manager, c.containerOr("headscale"))' internal/headscale/service_control_b533.go \
  || A_MISS="${A_MISS}the facts do not carry the measured caps"$'\n'
grep -q 'v.RestartMode = facts.Restart.Mode()' "$VIEW" \
  || A_MISS="${A_MISS}the page does not read the measured mode"$'\n'
grep -q '{{t .RestartModeKey}}' "$TPL" \
  || A_MISS="${A_MISS}the page does not name the door it will use"$'\n'
if [ -z "$A_MISS" ]; then ok "A: applier → docker → root-direct → installable → nothing, measured on every render and named on the page"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the docker door is real -----------------------------------------------------------------
B_MISS=""
grep -q 'func RestartContainer(ctx context.Context, container string) error {' "$RESTART" \
  || B_MISS="${B_MISS}RestartContainer is missing — the docker rung would be a promise without code"$'\n'
grep -q 'if container == "" {' "$RESTART" \
  || B_MISS="${B_MISS}an empty container name is not refused (docker would be asked about a nameless container)"$'\n'
grep -q 'func restartContainerUnixSocket(ctx context.Context, container string) error {' "$RESTART" \
  || B_MISS="${B_MISS}the socket fallback is missing — a minimal host may have the mount and no CLI"$'\n'
grep -q 'case headscale.RestartViaDocker:' "$VIEW" \
  || B_MISS="${B_MISS}the restart handler has no docker branch"$'\n'
grep -q 'headscale.RestartContainer(ctx, container)' "$VIEW" \
  || B_MISS="${B_MISS}the handler never calls the docker door"$'\n'
grep -q 'headscale.restart_docker' "$VIEW" \
  || B_MISS="${B_MISS}a docker restart is not audited"$'\n'
if [ -z "$B_MISS" ]; then ok "B: the docker door restarts the container (CLI, socket fallback), refuses an empty name, and is audited"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: install from the page, privilege first ---------------------------------------------------
C_MISS=""
grep -q 'func (s \*Service) PostAdminHeadscaleServiceInstallHelper(w http.ResponseWriter, r \*http.Request) {' "$VIEW" \
  || C_MISS="${C_MISS}the install handler is missing — the button would post nowhere"$'\n'
grep -q 'POST /admin/headscale/service/install-helper' cmd/skygate/routes_headscale.go \
  || C_MISS="${C_MISS}the install route is not registered"$'\n'
grep -q 'func InstallServiceHelper(ctx context.Context, caps RestartCaps) (HelperInstallResult, error) {' "$RESTART" \
  || C_MISS="${C_MISS}InstallServiceHelper is missing"$'\n'
# the refusal must be decided BEFORE the script lookup
if awk '/func InstallServiceHelper/,/findServiceHelperInstaller\(\)/' "$RESTART" | grep -q 'not root and sudo is not available'; then :; else
  C_MISS="${C_MISS}the privilege refusal is not decided before the script lookup — «нельзя» would read as «файла нет»"$'\n'
fi
grep -q 'func ProbePasswordlessSudo(ctx context.Context) bool {' "$RESTART" \
  || C_MISS="${C_MISS}the sudo capability is not measured"$'\n'
grep -q 'headscale.ProbePasswordlessSudo(ctx)' "$VIEW" \
  || C_MISS="${C_MISS}the handler does not measure passwordless sudo before escalating"$'\n'
grep -q 'headscale.helper_install_refused' "$VIEW" \
  || C_MISS="${C_MISS}a refused install is not audited"$'\n'
grep -q 'headscale.helper_installed' "$VIEW" \
  || C_MISS="${C_MISS}a successful install is not audited"$'\n'
if [ -z "$C_MISS" ]; then ok "C: the page installs the helper itself only as root or with passwordless sudo, privilege checked first, every outcome audited"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: restricted install explains itself and hands over the command -----------------------------
D_MISS=""
grep -q 'func manualInstallCommand(caps headscale.RestartCaps) string {' "$VIEW" \
  || D_MISS="${D_MISS}manualInstallCommand is missing — a restricted install would have no instruction"$'\n'
grep -q 'sudo bash deploy/install-service-helper.sh' "$VIEW" \
  || D_MISS="${D_MISS}the manual command for a native host is not produced"$'\n'
grep -q 'docker compose restart ' "$VIEW" \
  || D_MISS="${D_MISS}a docker install without the socket gets no manual command"$'\n'
grep -q '{{if .CanInstall}}' "$TPL" \
  || D_MISS="${D_MISS}the page does not gate the install button on the measured capability"$'\n'
grep -q '{{else if .ManualInstallCmd}}' "$TPL" \
  || D_MISS="${D_MISS}the page has no manual branch"$'\n'
grep -q '{{.ManualInstallCmd}}' "$TPL" \
  || D_MISS="${D_MISS}the manual command is not rendered"$'\n'
if [ -z "$D_MISS" ]; then ok "D: a restricted install says why, shows the exact command, and never renders a button it cannot honour"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: the version declaration sets itself ------------------------------------------------------
E_MISS=""
grep -q 'func ResolveDeclaredPin(envPin, storedPin, storedSource string) (string, VersionPinSource) {' "$PINFILE" \
  || E_MISS="${E_MISS}ResolveDeclaredPin is missing"$'\n'
grep -q 'func AutoPinnable(source VersionPinSource) bool {' "$PINFILE" \
  || E_MISS="${E_MISS}AutoPinnable is missing — the panel could overwrite the operator's value"$'\n'
grep -q 'return source == PinSourceAuto || source == PinSourceNone' "$PINFILE" \
  || E_MISS="${E_MISS}AutoPinnable no longer excludes env and manual pins"$'\n'
grep -q 'headscale.version_pin' "$PINFILE" \
  || E_MISS="${E_MISS}the stored declaration has no database key"$'\n'
grep -q 'b.persistAutoVersionPin' cmd/skygate/boot_monitors.go \
  || E_MISS="${E_MISS}the boot path does not keep the AUTO declaration"$'\n'
grep -q 'func (b bootCtx) persistAutoVersionPin(' cmd/skygate/boot_headscale_version_pin_b542.go \
  || E_MISS="${E_MISS}persistAutoVersionPin is missing"$'\n'
grep -q 's.resolveVersionPin(s.cfgHeadscaleVersionPin(), version.Detected)' "$VIEW" \
  || E_MISS="${E_MISS}the page render does not refresh the AUTO declaration (a long-running process would never update it)"$'\n'
grep -q '"VersionPin"' "$VIEW" \
  || E_MISS="${E_MISS}the page data does not carry the resolved declaration"$'\n'
grep -q '{{t .VersionPinSource}}' "$TPL" \
  || E_MISS="${E_MISS}the page does not show WHERE the declaration came from"$'\n'
if [ -z "$E_MISS" ]; then ok "E: env → manual → auto; the panel writes the detected version itself and never overwrites the operator's word; the source is shown"
else while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"; fi

# --- F: i18n pairs, tests, bookkeeping ------------------------------------------------------------
F_MISS=""
for key in headscale_service.restart_via_helper headscale_service.restart_via_docker \
           headscale_service.restart_via_direct headscale_service.install_helper_sudo \
           headscale_service.install_helper_manual headscale_service.install_helper_btn \
           headscale_service.install_helper_manual_cmd headscale_service.install_helper_ok \
           headscale_service.install_helper_manual_needed headscale_service.install_helper_incomplete \
           headscale_service.restarted_docker headscale_service.restarted_direct \
           headscale_admin.version_pin_source_env headscale_admin.version_pin_source_manual \
           headscale_admin.version_pin_source_auto; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_admin.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] \
    || F_MISS="${F_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
for f in internal/headscale/service_restart_b542_test.go \
         internal/headscale_version/version_pin_b542_test.go \
         internal/handlers/headscale_page_render_b542_test.go; do
  [ -f "$f" ] || F_MISS="${F_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || F_MISS="${F_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B542"' scripts/verify_pre_deploy.sh || F_MISS="${F_MISS}verify_pre_deploy.sh does not register B542"$'\n'
git ls-files --error-unmatch scripts/check_b542_headscale_self_service.sh >/dev/null 2>&1 \
  || F_MISS="${F_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B542\*\*' AGENTS.md || F_MISS="${F_MISS}AGENTS.md's block index carries no B542 line"$'\n'
if [ -z "$F_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/headscale_version/ ./internal/handlers/ -run 'TestB542' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "F: 15 i18n keys in both catalogues, three tracked test files, catalog + index, every TestB542 green" ;;
      *) bad "F: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "F: go test -run TestB542 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "F: $l"; done <<< "$F_MISS"
fi

printf '\nB542: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
