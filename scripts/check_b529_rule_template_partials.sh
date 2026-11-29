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
# STEP 2 (same release): the USER rules page carried FIVE copies of its preferred-badge cell, and
# they had DIVERGED — two of them (the ungrouped tail and the grouped fan-out table) had no
# `served_by_owner` branch at all, so a rule the ASSIGNMENT TABLE serves (B439: the traffic flows,
# only the relay differs) was painted red as "wrong" in exactly the tables an operator scans. They
# are now one `{{define "rule-preferred-cell"}}` in `templates/exit_rules_partials.html`, called
# five times with a `dict` (the funcmap gained one: `{{template}}` takes a single value and Go
# templates have no literal constructor, which is WHY the copies came to exist). The two missing
# branches are the only behaviour change; tooltip short/long forms are preserved exactly.
#
# WHAT IT STILL DOES NOT CLAIM: `admin/exit_nodes.html` (1 397 lines) duplicates almost nothing
# INSIDE itself — its sharing question is between pages, and it is a separate block.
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
# The USER page and its partial (B529 step 2). Its five copies were not identical: that is why it
# needed a dict-taking partial instead of a bare {{template ... .}}.
MY_PAGE=internal/handlers/templates/exit_rules.html
MY_PART=internal/handlers/templates/exit_rules_partials.html
MY_LINE_BUDGET=1523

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
if [ -f "$MY_PART" ]; then
  grep -q '{{define "rule-preferred-cell"}}' "$MY_PART" \
    || A_MISS="${A_MISS}the user partial does not define rule-preferred-cell"$'\n'
  for status in approved auto_pending pending served_by_owner wrong; do
    grep -qF "eq \$status \"$status\"" "$MY_PART" \
      || A_MISS="${A_MISS}the user partial lost the $status branch"$'\n'
  done
  # the tooltip forms the five copies disagreed about: both must be present, because the target-row
  # table cannot name a relay (short) while a device-scoped table can (long)
  for k in approved_in_headscale_title_short pending_in_headscale_title_short; do
    grep -qF "$k" "$MY_PART" || A_MISS="${A_MISS}the user partial lost the $k tooltip form"$'\n'
  done
  grep -qF 'approved_in_headscale_title' "$MY_PART" \
    || A_MISS="${A_MISS}the user partial lost the long approved tooltip form"$'\n'
  git ls-files --error-unmatch "$MY_PART" >/dev/null 2>&1 \
    || A_MISS="${A_MISS}${MY_PART} is NOT tracked by git (trap 11)"$'\n'
else
  A_MISS="${A_MISS}${MY_PART} is missing — the user page's badge has no definition"$'\n'
fi
if [ -z "$A_MISS" ]; then
  ok "A: admin-rule-cells carries all six cells; rule-preferred-cell carries all FIVE states (incl. served_by_owner) and both tooltip forms; both files are tracked"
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
my_copies=$(grep -cF '<td class="col-preferred">' "$MY_PAGE" 2>/dev/null || true)
[ "${my_copies:-1}" = "0" ] \
  || B_MISS="${B_MISS}${MY_PAGE} still carries ${my_copies} inline preferred cell(s)"$'\n'
my_calls=$(grep -cF '{{template "rule-preferred-cell"' "$MY_PAGE" 2>/dev/null || true)
[ "${my_calls:-0}" = "5" ] \
  || B_MISS="${B_MISS}${MY_PAGE} calls rule-preferred-cell ${my_calls} time(s), expected exactly 5"$'\n'
my_defines=$(grep -h -cF '{{define "rule-preferred-cell"}}' internal/handlers/templates/*.html 2>/dev/null | awk '{s+=$1} END{print s+0}')
[ "${my_defines:-0}" = "1" ] \
  || B_MISS="${B_MISS}rule-preferred-cell is defined ${my_defines} time(s) — the point is ONE definition"$'\n'
if [ -z "$B_MISS" ]; then
  ok "B: both pages carry zero copies; the admin partial is called 3 times, the user partial 5, and each define exists exactly once"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the page only gets smaller ---------------------------------------------
lines=$(wc -l < "$PAGE" 2>/dev/null | tr -d ' ')
my_lines=$(wc -l < "$MY_PAGE" 2>/dev/null | tr -d ' ')
C_MISS2=""
[ "${lines:-0}" -le "$LINE_BUDGET" ] \
  || C_MISS2="${C_MISS2}${PAGE} is ${lines} lines (budget ${LINE_BUDGET})"$'\n'
[ "${my_lines:-99999}" -le "$MY_LINE_BUDGET" ] \
  || C_MISS2="${C_MISS2}${MY_PAGE} is ${my_lines} lines (budget ${MY_LINE_BUDGET})"$'\n'
if [ -z "$C_MISS2" ]; then
  ok "C: admin page ${lines}/${LINE_BUDGET} lines, user page ${my_lines}/${MY_LINE_BUDGET} — both can only fall, like the B525 ratchet"
else
  bad "C: a page grew past its frozen budget: ${C_MISS2}"
fi

# --- D: bookkeeping -------------------------------------------------------------
D_MISS=""
HELPER=internal/handlers/exit_rules_render_b376_test.go
grep -q 'fs.Glob(templatesFS, "templates/\*_partials.html")' "$HELPER" 2>/dev/null \
  || D_MISS="${D_MISS}the render helper no longer parses ROOT-level *_partials.html — the user page's partial would fail with 'no such template' in tests only"$'\n'
grep -q 'fs.Glob(templatesFS, "templates/\*/\*_partials.html")' "$HELPER" 2>/dev/null \
  || D_MISS="${D_MISS}the render helper no longer parses nested *_partials.html — the admin page's partial would fail in tests only"$'\n'
# dict is a NAMED function registered in the map (B525 forced the split: a closure inside the map
# literal grew LoadTemplates past its budget). Both halves are pinned, so "dict exists" cannot be
# satisfied by a helper nobody registered — or by a registration with no implementation.
grep -qF '"dict": templateDict,' internal/handlers/templates.go \
  || D_MISS="${D_MISS}the production funcmap no longer REGISTERS dict"$'\n'
grep -qF 'func templateDict(kv ...any) (map[string]any, error)' internal/handlers/templates.go \
  || D_MISS="${D_MISS}the production templateDict() helper is gone — a multi-argument partial could not be called"$'\n'
grep -qF '"dict":' "$HELPER" 2>/dev/null \
  || D_MISS="${D_MISS}the test funcmap lost dict — it must mirror production"$'\n'
git ls-files --error-unmatch "$MY_PART" >/dev/null 2>&1 \
  || D_MISS="${D_MISS}${MY_PART} is NOT tracked by git"$'\n'
grep -q '"B529"' scripts/verify_pre_deploy.sh || D_MISS="${D_MISS}verify_pre_deploy.sh does not register B529"$'\n'
git ls-files --error-unmatch scripts/check_b529_rule_template_partials.sh >/dev/null 2>&1 \
  || D_MISS="${D_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B529\*\*' AGENTS.md || D_MISS="${D_MISS}AGENTS.md's block index carries no B529 line"$'\n'
if [ -z "$D_MISS" ]; then ok "D: the helper parses BOTH partial levels, dict exists in production and in the harness, and both partials are tracked"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"; fi

printf '\nB529: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
