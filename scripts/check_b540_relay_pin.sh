#!/usr/bin/env bash
# check_b540_relay_pin.sh
#
# 2026-11-29 (B540) — the operator: «для закрепления необходимо переходить на другую страницу что не
# удобно». Merging the relay surfaces turned up three defects on the two pages that own them.
#
# WHY. (1) Pinning a CLIENT to a relay is `tailscale debug force-prefer-derp <region>`, and the only
# place that printed it was the help card on /admin/derp — with a LITERAL region id:
# `sudo tailscale debug force-prefer-derp 900`. That is right on exactly one install; elsewhere it
# names a region that does not exist (or somebody else's relay), and with several relays configured
# the operator cannot even tell which row 900 is. (2) Under «Постоянно (через node-attrs)» the same
# card printed `sudo tailscale set --netfilter-mode=...` — a packet-filter flag that has nothing to
# do with DERP preference, ending in a `...` an operator could paste verbatim; and the mobile line
# named the region by hand. (3) The success flashes on /admin/derp/relays were printed as CODES —
# «added», «updated», «toggled», «test_3=245ms» — in both languages, because the success half never
# got i18n keys while the error half was translated inside the TEMPLATE.
#
# WHAT IT PINS
#   A. the pin command is BUILT from the row (its own region) and only for a row a client can be
#      pinned to — a relay node, published into the map, with a known region;
#   B. the relays page prints it per row, says so when a row cannot be pinned to, and no admin
#      template carries the literal 900 any more;
#   C. the /admin/derp block is a partial a test can EXECUTE, and the rendered output no longer
#      offers the netfilter placeholder;
#   D. both flash halves are resolved in the HANDLER (ok codes get sentences, unknown codes are
#      passed through instead of swallowed), and the template no longer translates them;
#   E. «Проверить все» exists on the ROWS — the legacy form could only probe derp.external_urls;
#   F. i18n pairs, tracked files, catalog registration and the AGENTS index.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
SRC=internal/feature/admin/derp_relays.go
PAGE=internal/handlers/templates/admin/derp_relays.html
STATUS=internal/handlers/templates/admin/derp.html
PART=internal/handlers/templates/admin/derp_partials.html
ROUTES=cmd/skygate/routes_admin_derp.go
[ -f "$SRC" ] && [ -f "$PAGE" ] || {
  printf 'B540: cannot locate the DERP relay sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B540 — pinning a client belongs on the relay row, and the relay page speaks in sentences"

# --- A: the command is built from the row ---------------------------------------
A_MISS=""
grep -qF 'func relayPinCommand(st RelayMapStatus) string {' "$SRC" \
  || A_MISS="${A_MISS}relayPinCommand is gone — the command would have to be a constant again"$'\n'
grep -qF 'fmt.Sprintf("sudo tailscale debug force-prefer-derp %d", st.RegionID)' "$SRC" \
  || A_MISS="${A_MISS}the command is not built from st.RegionID — that literal is exactly what was wrong with 900"$'\n'
for guard in '!st.Published' 'st.Kind != derphealth.RelayKindNode' 'st.RegionID <= 0'; do
  grep -qF "$guard" "$SRC" \
    || A_MISS="${A_MISS}relayPinCommand lost the guard ${guard} — a client would be pinned to a relay the map does not carry"$'\n'
done
grep -qF 'st.PinCommand = relayPinCommand(st)' "$SRC" \
  || A_MISS="${A_MISS}the map status builder no longer fills PinCommand, so the page would render nothing"$'\n'
if [ -z "$A_MISS" ]; then
  ok "A: the command carries the row's own region and refuses unpublished rows, non-node rows and rows without a region"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"
fi

# --- B: the page prints it, and the literal is gone ------------------------------
B_MISS=""
grep -qF '{{.PinCommand}}' "$PAGE" \
  || B_MISS="${B_MISS}${PAGE} does not render .PinCommand — the pin control is not on the page"$'\n'
grep -qF '{{t "derp.relays_pin_na"}}' "$PAGE" \
  || B_MISS="${B_MISS}${PAGE} has no branch for a row that cannot be pinned to — it would look like an empty cell"$'\n'
grep -qF '{{tf "derp.relays_pin_mobile" .RegionID}}' "$PAGE" \
  || B_MISS="${B_MISS}${PAGE} does not name the region in the mobile instruction"$'\n'
literal=$(grep -rF 'force-prefer-derp 900' internal/handlers/templates/ 2>/dev/null | wc -l | tr -d ' ')
[ "${literal:-1}" = "0" ] \
  || B_MISS="${B_MISS}an admin template still hardcodes region 900 (${literal} occurrence(s))"$'\n'
if [ -z "$B_MISS" ]; then
  ok "B: the map table carries the per-row command, the unpinnable branch and the region in the mobile hint; no template hardcodes 900"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the /admin/derp block is executable and honest --------------------------
C_MISS=""
[ -f "$PART" ] || C_MISS="${C_MISS}${PART} is missing — the pin block is back inline, where no test can execute it"$'\n'
if [ -f "$PART" ]; then
  grep -qF '{{define "derp-pin-help"}}' "$PART" \
    || C_MISS="${C_MISS}the partial does not define derp-pin-help"$'\n'
  grep -qF '{{if .RegionID}}' "$PART" \
    || C_MISS="${C_MISS}the partial lost the guard that refuses to invent a region"$'\n'
  grep -qF 'force-prefer-derp {{.RegionID}}' "$PART" \
    || C_MISS="${C_MISS}the partial no longer builds the command from the measured region"$'\n'
  grep -qF 'derp-pin-help' "$STATUS" \
    || C_MISS="${C_MISS}${STATUS} no longer calls the partial"$'\n'
  grep -qF 'derp.pin_perm_body' "$PART" \
    || C_MISS="${C_MISS}the honest «permanent» explanation is gone — the fake command would come back"$'\n'
  git ls-files --error-unmatch "$PART" >/dev/null 2>&1 \
    || C_MISS="${C_MISS}${PART} is NOT tracked by git (trap 11)"$'\n'
fi
if [ -z "$C_MISS" ]; then
  ok "C: the pin block is a partial built from the measured region, and the rendered output is covered by TestB540_ThePlaceholderCommandIsGone"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"
fi

# --- D: both flash halves are resolved in the handler ---------------------------
D_MISS=""
grep -qF 'func relayFlashText(lang, raw string) string {' "$SRC" \
  || D_MISS="${D_MISS}relayFlashText is gone — success codes would be printed as identifiers again"$'\n'
grep -qF 'func relayErrText(lang, code string) string {' "$SRC" \
  || D_MISS="${D_MISS}relayErrText is gone — the error half would move back into the template"$'\n'
grep -qF '"FlashSuccess": relayFlashText(lang, r.URL.Query().Get("ok"))' "$SRC" \
  || D_MISS="${D_MISS}the success flash is not resolved in the handler"$'\n'
grep -qF '"FlashError":   relayErrText(lang, r.URL.Query().Get("err"))' "$SRC" \
  || D_MISS="${D_MISS}the error flash is not resolved in the handler"$'\n'
if [ -f "$PAGE" ]; then
  grep -qF 'derp.relays_err_%s' "$PAGE" \
    && D_MISS="${D_MISS}${PAGE} still translates the error code itself — one mechanism per page, and it belongs in the handler"$'\n'
fi
if [ -z "$D_MISS" ]; then
  ok "D: ok and err codes are both resolved by the handler, and the template prints the sentence it is given"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"
fi

# --- E: «Проверить все» probes the ROWS ----------------------------------------
E_MISS=""
grep -qF 'func (s *Service) PostAdminDerpRelaysTestAll(w http.ResponseWriter, r *http.Request) {' "$SRC" \
  || E_MISS="${E_MISS}the test-all handler is gone — the legacy form is the only place that probes everything"$'\n'
grep -qF 'POST /admin/derp/relays/test-all' "$ROUTES" \
  || E_MISS="${E_MISS}the route is not registered in ${ROUTES}"$'\n'
grep -qF 'action="/admin/derp/relays/test-all"' "$PAGE" \
  || E_MISS="${E_MISS}${PAGE} has no form posting to test-all"$'\n'
grep -qF 'derphealth.ClassifyRelayURL(row.URL); kind != derphealth.RelayKindNode' "$SRC" \
  || E_MISS="${E_MISS}test-all does not skip non-node URLs — a derpmap document would be counted as a failed relay"$'\n'
if [ -z "$E_MISS" ]; then
  ok "E: test-all probes the stored relay ROWS (not the legacy CSV) and is wired route → handler → form"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"
fi

# --- F: i18n pairs, tests, bookkeeping -----------------------------------------
F_MISS=""
for key in derp.relays_pin_col derp.relays_pin_na derp.relays_pin_scope derp.relays_pin_mobile \
           derp.relays_test_all_btn derp.relays_test_all_help derp.relays_ok_added \
           derp.relays_ok_updated derp.relays_ok_deleted derp.relays_ok_toggled \
           derp.relays_ok_tested derp.relays_ok_test_all \
           derp.pin_perm_body derp.pin_no_region derp.pin_row_link; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_derp.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] \
    || F_MISS="${F_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN) — the panel would answer in the other language or print the key"$'\n'
done
for f in internal/feature/admin/derp_relays_pin_b540_test.go \
         internal/handlers/derp_relays_pin_render_b540_test.go \
         internal/handlers/derp_pin_help_render_b540_test.go; do
  [ -f "$f" ] || F_MISS="${F_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || F_MISS="${F_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B540"' scripts/verify_pre_deploy.sh || F_MISS="${F_MISS}verify_pre_deploy.sh does not register B540"$'\n'
git ls-files --error-unmatch scripts/check_b540_relay_pin.sh >/dev/null 2>&1 \
  || F_MISS="${F_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B540\*\*' AGENTS.md || F_MISS="${F_MISS}AGENTS.md's block index carries no B540 line"$'\n'
if [ -z "$F_MISS" ]; then
  if OUT=$(go test ./internal/feature/admin/ ./internal/handlers/ -run 'TestB540' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "F: 15 i18n keys in BOTH catalogues, three tracked test files, catalog + index, and every TestB540 passes" ;;
      *) bad "F: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "F: go test -run TestB540 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "F: $l"; done <<< "$F_MISS"
fi

printf '\nB540: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
