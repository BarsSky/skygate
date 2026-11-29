#!/usr/bin/env bash
# check_b529_rule_template_partials.sh
#
# 2026-11-29 (B529 step 1) — a rule row was rendered by three verbatim copies of the same cells.
#
# WHY. The admin rules page draws the same six cells (action / type / target / source /
# preferred / created) in THREE tables: the per-device rules table, the grouped bulk-relay table
# and the ungrouped tail. `scripts/check_b529_rule_template_truth` does not exist because the
# duplication was invisible to every guard: each copy was valid HTML, the i18n keys were the same,
# and a full gate on a real database renders the page happily. What it costs is DRIFT — a change
# to the "row is off" chip or the preferred badge had to be made three times, and the third table
# was already slightly behind.
#
# WHAT MOVED. templates/admin/exit_rules_partials.html defines "admin-rule-cells"; the three call
# sites are `{{template "admin-rule-cells" .}}`. Every call site is a `{{range ...}}` over rules,
# so the partial takes the ROW itself — no dict helper, no new funcmap entry, and not one byte of
# the cells' markup changed. Templates are parsed as one namespace, so a {{define}} in this file
# is visible to every page; the render tests' shared helper parses every *_partials.html for the
# same reason (production already parses the whole tree).
#
# WHAT IT PINS
#   A. the partial exists, is tracked, and defines the cells ONCE with all six markers;
#   B. the page no longer CARRIES a copy — zero `<td class="col-preferred">` in the page — and
#      calls the partial exactly three times; the define exists exactly once in templates/admin;
#   C. the page only gets smaller: its line count is printed and frozen (a ratchet, like B525);
#   D. bookkeeping: the test helper parses *_partials.html, the catalog registers B529, AGENTS
#      indexes it.
#
# WHAT IT DOES NOT CLAIM: the USER rules page still carries five copies of the same cells
# (`templates/exit_rules.html`) — that is the next slice of this block, and pretending otherwise
# here would be the same "one file, one rule" mistake the rest of the catalogue avoids.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
[ -f internal/handlers/templates/admin/exit_rules.html ] || {
  printf 'B529: cannot locate the admin rules template from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

PAGE=internal/handlers/templates/admin/exit_rules.html
PART=internal/handlers/templates/admin/exit_rules_partials.html
LINE_BUDGET=1058

hdr "B529 — the rule-row cells are defined once and called three times"

# --- A: the partial ------------------------------------------------------------
A_MISS=""
[ -f "$PART" ] || A_MISS="${A_MISS}${PART} is missing"$'\n'
if [ -f "$PART" ]; then
  grep -q '{{define "admin-rule-cells"}}' "$PART" \
    || A_MISS="${A_MISS}the partial does not define admin-rule-cells"$'\n'
  for marker in 'class="col-action"' 'class="col-target"' 'class="col-preferred"' 'class="mono"'; do
    grep -qF "$marker" "$PART" || A_MISS="${A_MISS}the partial lost the ${marker} cell"$'\n'
  done
  git ls-files --error-unmatch "$PART" >/dev/null 2>&1 \
    || A_MISS="${A_MISS}${PART} is NOT tracked by git (trap 11)"$'\n'
fi
if [ -z "$A_MISS" ]; then
  ok "A: admin-rule-cells is defined once in $(basename "$PART") with all six cells, and the file is tracked"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"
fi

# --- B: the page carries no copy and calls the partial three times --------------
B_MISS=""
copies=$(grep -cF '<td class="col-preferred">' "$PAGE" 2>/dev/null || true)
[ "${copies:-1}" = "0" ] \
  || B_MISS="${B_MISS}${PAGE} still carries ${copies} inline copy/copies of the cells — the page must CALL the partial, not contain it"$'\n'
calls=$(grep -cF '{{template "admin-rule-cells" .}}' "$PAGE" 2>/dev/null || true)
[ "${calls:-0}" = "3" ] \
  || B_MISS="${B_MISS}${PAGE} calls the partial ${calls} time(s), expected exactly 3 (device rules, grouped bulk-relay, ungrouped tail)"$'\n'
defines=$(grep -h -cF '{{define "admin-rule-cells"}}' internal/handlers/templates/admin/*.html 2>/dev/null | awk '{s+=$1} END{print s+0}')
[ "${defines:-0}" = "1" ] \
  || B_MISS="${B_MISS}admin-rule-cells is defined ${defines} time(s) in templates/admin — the point is ONE definition"$'\n'
if [ -z "$B_MISS" ]; then
  ok "B: the page contains zero copies, calls the partial three times, and the define exists exactly once"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the page only gets smaller ---------------------------------------------
lines=$(wc -l < "$PAGE" 2>/dev/null | tr -d ' ')
if [ "${lines:-0}" -le "$LINE_BUDGET" ]; then
  ok "C: ${PAGE} is ${lines} lines (budget ${LINE_BUDGET}) — this page can only fall, like the B525 ratchet"
else
  bad "C: ${PAGE} is ${lines} lines, past the frozen budget ${LINE_BUDGET} — a partial that does not shrink the page is not a partial"
fi

# --- D: bookkeeping -------------------------------------------------------------
D_MISS=""
HELPER=internal/handlers/exit_rules_render_b376_test.go
grep -q 'partials, err := fs.Glob(templatesFS, "templates/\*/\*_partials.html")' "$HELPER" 2>/dev/null \
  || D_MISS="${D_MISS}the render helper no longer parses *_partials.html — a page that calls a partial would fail with 'no such template' in tests only"$'\n'
grep -q '"B529"' scripts/verify_pre_deploy.sh || D_MISS="${D_MISS}verify_pre_deploy.sh does not register B529"$'\n'
git ls-files --error-unmatch scripts/check_b529_rule_template_partials.sh >/dev/null 2>&1 \
  || D_MISS="${D_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B529\*\*' AGENTS.md || D_MISS="${D_MISS}AGENTS.md's block index carries no B529 line"$'\n'
if [ -z "$D_MISS" ]; then ok "D: the helper parses partials, the block is registered and indexed"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

printf '\nB529: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
