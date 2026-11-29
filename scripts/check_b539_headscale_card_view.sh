#!/usr/bin/env bash
# check_b539_headscale_card_view.sh
#
# 2026-11-29 (B539) — /admin/headscale did not render AT ALL. The operator's screenshot:
#
#   render: template: layout.html:370:2: executing "layout" at <error calling renderBody>:
#   template: headscale.html:118:7: executing "body-admin-headscale" at <.PostRestartText>:
#   can't evaluate field PostRestartText in type admin.headscaleServiceView
#
# WHY. The B535 release added a post-restart verdict to the service card. The handler resolved it
# to display text and put it in the PAGE-DATA map, but the template reads it INSIDE
# `{{with .Service}}` — where `.` is the service VIEW, not the page data. A page-data key has no
# field on the view, so the lookup is a hard execution error (a missing MAP key, by contrast, only
# prints "<no value>"), and html/template aborts the whole layout: one wrong dot took down the
# page, not just one line of it.
#
# WHY NOBODY SAW IT. Every existing guard for that card looks at TEXT: grep for the i18n key, a Go
# test over the table rows, a render test of the exit-rules body. A template that points at a
# field which does not exist is invisible to all of them — the ONLY detector is executing the
# block against the real type (or parsing the two together). That is what
# internal/handlers/headscale_card_fields_test.go now does: go/ast parses ../feature/admin/
# headscale.go, counts braces to find the `{{with .Service}}` block, and requires every bare-dot
# field in it to exist on headscaleServiceView. It is self-proving: a planted `.PostRestartText`
# must be SEEN and a `$.FlashSuccess` (page data, legitimately reached with `$`) must NOT be.
#
# WHAT IT PINS
#   A. the text lives on the VIEW and is resolved with the REQUEST's language, all five verdict
#      keys exist in BOTH catalogues (i18n.T of a missing key renders the key itself), and the view
#      type is EXPORTED under an alias so the rendering layer can construct it;
#   B. the page-data key is gone while the template still RENDERS the text (a deletion is not a
#      fix) and the block carries the B539 note explaining why the dot is the view;
#   C. TWO guards run green: the static one (TestB539_HeadscaleCardReadsOnlyViewFields + its
#      planted-violation half) and the EXECUTING one (the real template rendered against the real
#      view, plus the assertion that the verdict is read from the view and not from page data —
#      the same pair the relays page has carried since B448);
#   D. bookkeeping: tracked files, catalog registration, AGENTS index.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
TPL=internal/handlers/templates/admin/headscale.html
VIEW=internal/feature/admin/headscale.go
TESTFILE=internal/handlers/headscale_card_fields_test.go
RENDER_TEST=internal/handlers/headscale_page_render_b539_test.go
[ -f "$TPL" ] && [ -f "$VIEW" ] || {
  printf 'B539: cannot locate the headscale page or its view from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B539 — the service card reads its own view, and the type is checked against the template"

# --- A: the text lives on the view, in the request's language -------------------
A_MISS=""
grep -qE '^\s+PostRestartText string$' "$VIEW" \
  || A_MISS="${A_MISS}headscaleServiceView has no PostRestartText field — the template's dot is this struct, so the lookup dies again"$'\n'
grep -qF 'svc.PostRestartText = i18n.T(lang, "headscale_service.post_restart_"+string(svc.PostRestart))' "$VIEW" \
  || A_MISS="${A_MISS}the verdict is not resolved onto the view with the REQUEST language — an English page would show Russian (or the key)"$'\n'
for v in none pending ok failed; do
  n=$(grep -c "\"headscale_service.post_restart_${v}\"" internal/i18n/catalog_admin.go 2>/dev/null || true)
  [ "${n:-0}" = "2" ] \
    || A_MISS="${A_MISS}headscale_service.post_restart_${v} appears ${n:-0} time(s) in catalog_admin.go, expected 2 (RU + EN) — i18n.T falls back to the KEY, and the card would print it"$'\n'
done
# The rendering layer cannot construct an UNEXPORTED type, which is exactly why no executing test
# existed; the alias (not a wrapper) keeps the render test looking at the REAL field set.
grep -qF 'type HeadscaleServiceView = headscaleServiceView' "$VIEW" \
  || A_MISS="${A_MISS}the view type is not exported under an alias — internal/handlers then cannot execute the card against it (a wrapper would hide the real fields)"$'\n'
if [ -z "$A_MISS" ]; then
  ok "A: PostRestartText is a view field resolved with the request language, the type is exported by alias, and all five verdict keys exist in RU and EN"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"
fi

# --- B: the page-data key is gone, the text is still rendered -------------------
B_MISS=""
keys=$(grep -cF '"PostRestartText":' "$VIEW" 2>/dev/null || true)
[ "${keys:-1}" = "0" ] \
  || B_MISS="${B_MISS}${VIEW} still puts PostRestartText in the page-data map (${keys} occurrence(s)) — exactly the spelling that crashed the page"$'\n'
grep -qF '{{.PostRestartText}}' "$TPL" \
  || B_MISS="${B_MISS}${TPL} no longer renders .PostRestartText — the operator loses the verdict instead of the crash"$'\n'
grep -qF 'B539' "$TPL" \
  || B_MISS="${B_MISS}${TPL} carries no B539 note — the next person will move the field back without knowing why it is where it is"$'\n'
# the block itself: `{{with .Service}}` must open before the read, i.e. the read is a VIEW field
withline=$(grep -nF '{{with .Service}}' "$TPL" | head -1 | cut -d: -f1)
readline=$(grep -nF '{{.PostRestartText}}' "$TPL" | head -1 | cut -d: -f1)
if [ -n "$withline" ] && [ -n "$readline" ]; then
  [ "$readline" -gt "$withline" ] \
    || B_MISS="${B_MISS}the read is at line ${readline}, before {{with .Service}} at ${withline} — then it is page data and the comment lies"$'\n'
else
  B_MISS="${B_MISS}could not locate {{with .Service}} (line '${withline:-?}') or the read (line '${readline:-?}')"$'\n'
fi
if [ -z "$B_MISS" ]; then
  ok "B: the page-data key is gone, the card still renders the verdict, and the read sits INSIDE the service block"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the two guards, both halves ---------------------------------------------
C_MISS=""
[ -f "$TESTFILE" ] || C_MISS="${C_MISS}${TESTFILE} is missing — nothing then checks the template against the struct"$'\n'
if [ -f "$TESTFILE" ]; then
  grep -qF 'func TestB539_HeadscaleCardReadsOnlyViewFields' "$TESTFILE" \
    || C_MISS="${C_MISS}the structural test is gone (TestB539_HeadscaleCardReadsOnlyViewFields)"$'\n'
  grep -qF 'func TestB539_DetectorSeesAPlantedViolation' "$TESTFILE" \
    || C_MISS="${C_MISS}the detector's self-proof is gone — a green check would then prove nothing"$'\n'
  grep -qF '$.FlashSuccess' "$TESTFILE" \
    || C_MISS="${C_MISS}the false-positive half is gone: the detector must NOT flag a legit \$.FlashSuccess page-data read"$'\n'
  grep -qF '../feature/admin/headscale.go' "$TESTFILE" \
    || C_MISS="${C_MISS}the test no longer parses the real view source — it would check a copy"$'\n'
  git ls-files --error-unmatch "$TESTFILE" >/dev/null 2>&1 \
    || C_MISS="${C_MISS}${TESTFILE} is NOT tracked by git (trap 11)"$'\n'
fi
# The EXECUTING half — the one the relays page has had since B448 and this page never did.
[ -f "$RENDER_TEST" ] || C_MISS="${C_MISS}${RENDER_TEST} is missing — nothing EXECUTES the page against the real view, which is the class this block exists to kill"$'\n'
if [ -f "$RENDER_TEST" ]; then
  grep -qF 'func TestB539_HeadscaleServiceCardExecutesWithTheRealView' "$RENDER_TEST" \
    || C_MISS="${C_MISS}the executing render test is gone"$'\n'
  grep -qF 'func TestB539_PostRestartTextIsReadFromTheView' "$RENDER_TEST" \
    || C_MISS="${C_MISS}the test pinning WHERE the verdict is read from is gone — moving it back into page data would then pass"$'\n'
  grep -qF 'admin.HeadscaleServiceView' "$RENDER_TEST" \
    || C_MISS="${C_MISS}the render test no longer builds the REAL view — it would execute the card against something else"$'\n'
  git ls-files --error-unmatch "$RENDER_TEST" >/dev/null 2>&1 \
    || C_MISS="${C_MISS}${RENDER_TEST} is NOT tracked by git (trap 11)"$'\n'
fi
if [ -z "$C_MISS" ]; then
  if OUT=$(go test ./internal/handlers/ -run 'TestB539_' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*|*"ok"$'\t'*) ok "C: both guards green — the template and headscaleServiceView agree statically, and the real page executes against the real view" ;;
      *) bad "C: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "C: go test ./internal/handlers/ -run TestB539_ exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"
fi

# --- D: bookkeeping -------------------------------------------------------------
D_MISS=""
grep -q '"B539"' scripts/verify_pre_deploy.sh || D_MISS="${D_MISS}verify_pre_deploy.sh does not register B539"$'\n'
git ls-files --error-unmatch scripts/check_b539_headscale_card_view.sh >/dev/null 2>&1 \
  || D_MISS="${D_MISS}this script is NOT tracked by git"$'\n'
git ls-files --error-unmatch "$TPL" >/dev/null 2>&1 \
  || D_MISS="${D_MISS}${TPL} is NOT tracked by git"$'\n'
grep -q '^- \*\*B539\*\*' AGENTS.md || D_MISS="${D_MISS}AGENTS.md's block index carries no B539 line"$'\n'
if [ -z "$D_MISS" ]; then ok "D: B539 is registered, and the script, the template and the test are tracked"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

printf '\nB539: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
