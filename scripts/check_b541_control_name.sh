#!/usr/bin/env bash
# check_b541_control_name.sh
#
# 2026-11-29 (B541) — the operator's screenshot:
#
#   «Имя управления указывает НЕ на этот хост. Клиенты tailnet не могут достучаться до headscale,
#    хотя служба работает — перезапуск здесь не поможет, нужно исправить A/AAAA-запись.»
#
# on an install where the service was `active/running`, the API answered (`0.29.7`), the shown
# "control address" was `http://127.0.0.1:50444` and «Адреса этого хоста» listed the seven real
# addresses — none of which was loopback.
#
# WHY (measured in the code). The card compared the PANEL's own API pipe (`HEADSCALE_URL`) with the
# host's addresses, and `localAddrs()` SKIPS loopback interfaces by design (it is the list the page
# shows as "this host's addresses"). So a loopback API address could never be recognised as this
# host: on every native install — panel and headscale on one machine, talking over loopback, which
# is the CORRECT layout — the verdict was red by construction, about an address NO CLIENT EVER DIALS.
# Two defects followed: the banner rendered on NameMismatch alone (API healthy or not), while the
# remediation that explains it sat inside `if !f.APIOK` — so the page shouted and offered no fix.
#
# WHAT IT PINS
#   A. the two addresses are separate values in the facts — APIURL (panel) and ControlURL (clients),
#      and the API address is NEVER used as the client one;
#   B. the client name comes from an ORDERED list of real install sources, never from the API URL,
#      and headscale's own `server_url` is parsed top-level only (the OIDC block carries one too);
#   C. loopback belongs to "this host" for the ownership question, so a loopback name is not
#      "elsewhere"; a name resolving ONLY to loopback is its own verdict;
#   D. an UNMEASURED client name makes no claim (info line + the setting that fixes it), and the
#      red banner keys are rendered separately;
#   E. the DNS remediation is offered whether or not the panel's own API answers, and its curl
#      points at the API address;
#   F. i18n pairs, executable render tests, catalog registration, AGENTS index.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
GO=internal/headscale/service_control_b533.go
TPL=internal/handlers/templates/admin/headscale.html
[ -f "$GO" ] && [ -f "$TPL" ] || {
  printf 'B541: cannot locate the headscale service card from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B541 — the panel's API pipe is not the name clients dial"

# --- A: two addresses, never one -----------------------------------------------------------------
A_MISS=""
grep -q 'APIURL       string' "$GO" \
  || A_MISS="${A_MISS}ServiceFacts has no APIURL — the panel's own address would be anonymous again"$'\n'
# The defect itself: the API base URL assigned to the client-facing field.
if grep -q 'f.ControlURL = c.BaseURL' "$GO"; then
  A_MISS="${A_MISS}the API base URL is assigned to ControlURL again — that is the exact false-alarm bug of v1.5.291"$'\n'
fi
grep -q 'f.APIURL = c.BaseURL' "$GO" \
  || A_MISS="${A_MISS}the API address is not recorded in APIURL"$'\n'
if [ -z "$A_MISS" ]; then ok "A: APIURL is the panel's address and ControlURL is never filled from it"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the client name has real sources, and the parser is top-level only ------------------------
B_MISS=""
grep -q 'func ClientControlURL(p ServiceProbe) (rawURL, source string) {' "$GO" \
  || B_MISS="${B_MISS}ClientControlURL is missing — there would be no honest source list"$'\n'
for src in SKYGATE_CONTROL_URL HEADSCALE_SERVER_URL SKYGATE_TS_LOGIN_SERVER; do
  grep -q "\"${src}\"" "$GO" || B_MISS="${B_MISS}the source list lost ${src}"$'\n'
done
grep -q 'func parseHeadscaleServerURL(cfg string) string {' "$GO" \
  || B_MISS="${B_MISS}parseHeadscaleServerURL is missing — headscale's own server_url could not be read"$'\n'
grep -q 'HasPrefix(line, " ")' "$GO" \
  || B_MISS="${B_MISS}the server_url parser no longer skips NESTED keys — the OIDC block carries its own server_url"$'\n'
grep -q 'headscale_config' "$GO" \
  || B_MISS="${B_MISS}the headscale_config source is gone from the facts"$'\n'
if [ -z "$B_MISS" ]; then ok "B: the client name comes from three env sources then headscale's own top-level server_url"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: loopback is this host; loopback-only is its own verdict -----------------------------------
C_MISS=""
grep -q 'func OwnedAddrs(local \[\]string) \[\]string {' "$GO" \
  || C_MISS="${C_MISS}OwnedAddrs is missing — the ownership question would keep excluding loopback"$'\n'
grep -q 'f.NameMismatch = ControlNamePointsElsewhere(f.ResolvedIPs, OwnedAddrs(f.LocalIPs))' "$GO" \
  || C_MISS="${C_MISS}the mismatch is not asked against OwnedAddrs, so 127.0.0.1 still looks foreign"$'\n'
grep -q 'func AllLoopback(addrs \[\]string) bool {' "$GO" \
  || C_MISS="${C_MISS}AllLoopback is missing — a loopback-only client name would be judged as 'elsewhere'"$'\n'
grep -q 'f.LoopbackOnly = !f.NameMismatch && AllLoopback(f.ResolvedIPs)' "$GO" \
  || C_MISS="${C_MISS}LoopbackOnly is not derived, so that defect has no verdict of its own"$'\n'
if [ -z "$C_MISS" ]; then ok "C: loopback counts as this host, and a loopback-ONLY client name is its own defect"
else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: an unmeasured client name makes no claim --------------------------------------------------
D_MISS=""
grep -q 'f.ControlURL, f.ClientSource = ClientControlURL(probe)' "$GO" \
  || D_MISS="${D_MISS}the collector does not resolve the client-facing URL through ClientControlURL"$'\n'
grep -q 'f.ClientUnmeasured = f.ClientSource == "none"' "$GO" \
  || D_MISS="${D_MISS}ClientUnmeasured is not derived from the source"$'\n'
grep -q 'if !f.ClientUnmeasured && f.Manager != "" && f.Manager != "none" {' "$GO" \
  || D_MISS="${D_MISS}the verdict is still evaluated without a client-facing name"$'\n'
grep -q '{{if .Facts.NameMismatch}}' "$TPL" \
  || D_MISS="${D_MISS}the page no longer renders the name-mismatch banner"$'\n'
grep -q '{{if .Facts.LoopbackOnly}}' "$TPL" \
  || D_MISS="${D_MISS}the page does not render the loopback-only verdict"$'\n'
grep -q '{{if .Facts.ClientUnmeasured}}' "$TPL" \
  || D_MISS="${D_MISS}the page has no neutral 'not measured' branch"$'\n'
grep -q 'headscale_service.client_unmeasured' "$TPL" \
  || D_MISS="${D_MISS}the 'not measured' sentence is not on the page"$'\n'
grep -q 'SKYGATE_CONTROL_URL' internal/i18n/catalog_admin.go \
  || D_MISS="${D_MISS}the 'not measured' sentence does not name the setting that fixes it"$'\n'
if [ -z "$D_MISS" ]; then ok "D: no client name means 'not measured' (info + the knob), and each verdict has its own branch"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

# --- E: the DNS fix is offered while the API is fine, and curls the API --------------------------
E_MISS=""
# The client-side findings must be a switch of their own (not nested in the API failure branch)…
grep -q 'case f.NameMismatch:' "$GO" \
  || E_MISS="${E_MISS}the name-mismatch remedy is not a case of its own — it would be gated by the API verdict again"$'\n'
grep -q 'case f.LoopbackOnly:' "$GO" \
  || E_MISS="${E_MISS}the loopback-only remedy is missing"$'\n'
grep -q 'case f.ClientUnmeasured:' "$GO" \
  || E_MISS="${E_MISS}the 'not measured' remedy is missing — the operator would not learn how to make it measurable"$'\n'
# …and the API branch must EXCLUDE the name problems, so the page never offers two contradictory
# fixes (the B533 rule). Its "client name unknown" case keeps a silent API reportable.
grep -q 'if !f.APIOK && !f.NameMismatch && !f.LoopbackOnly {' "$GO" \
  || E_MISS="${E_MISS}the API verdict is not separated from the client-name verdicts — two contradictory fixes could be offered at once"$'\n'
grep -q 'apiURL := orDefault(f.APIURL' "$GO" \
  || E_MISS="${E_MISS}remediations no longer resolve the API address for their curl commands"$'\n'
if grep -q 'curl -fsS "+controlURL' "$GO"; then
  E_MISS="${E_MISS}a remediation still curls the CLIENT name as if it were the API"$'\n'
fi
if [ -z "$E_MISS" ]; then ok "E: client-side findings are independent of the API verdict, and every curl targets the API address"
else while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$E_MISS"; fi

# --- F: i18n pairs, tests, bookkeeping ------------------------------------------------------------
F_MISS=""
for key in headscale_service.fact_api_url headscale_service.fact_api_url_help \
           headscale_service.fact_client_source_help headscale_service.fact_client_source_control_url_env \
           headscale_service.fact_client_source_headscale_server_url_env \
           headscale_service.fact_client_source_login_server_env \
           headscale_service.fact_client_source_headscale_config \
           headscale_service.client_unmeasured headscale_service.client_unmeasured_short \
           headscale_service.loopback_control; do
  n=$(grep -c "\"${key}\":" internal/i18n/catalog_admin.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] \
    || F_MISS="${F_MISS}${key} appears ${n:-0} time(s), expected 2 (RU + EN)"$'\n'
done
for f in internal/headscale/service_control_b541_test.go \
         internal/handlers/headscale_page_render_b541_test.go; do
  [ -f "$f" ] || F_MISS="${F_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || F_MISS="${F_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B541"' scripts/verify_pre_deploy.sh || F_MISS="${F_MISS}verify_pre_deploy.sh does not register B541"$'\n'
git ls-files --error-unmatch scripts/check_b541_control_name.sh >/dev/null 2>&1 \
  || F_MISS="${F_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B541\*\*' AGENTS.md || F_MISS="${F_MISS}AGENTS.md's block index carries no B541 line"$'\n'
if [ -z "$F_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ ./internal/handlers/ -run 'TestB541' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "F: 10 i18n keys in both catalogues, both test files tracked, catalog + index, every TestB541 green" ;;
      *) bad "F: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "F: go test -run TestB541 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "F: $l"; done <<< "$F_MISS"
fi

printf '\nB541: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
