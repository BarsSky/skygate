#!/usr/bin/env bash
# check_b530_pref_data_boundary.sh
#
# 2026-11-29 (B530 step 1) — "where does the reconciler write?" must have ONE answer.
#
# The audit (docs/ROADMAP.md §8) measured 257 `db.*` call sites in internal/feature/exit_rules
# across 44 files, and the plan is explicit that the 2 567-site figure is NOT one refactor. B530
# therefore moves one coherent slice at a time; this is the first: the PREFERRED-EXIT
# RECONCILER — the only part of the package that WRITES on a timer, and the part fourteen
# contracts already watch.
#
# WHAT MOVED
#   Every `db.<data function>` call the reconciler made (19 of them across the five
#   reconciler_*.go files) now goes through `prefStore` (internal/feature/exit_rules/
#   pref_store_b530.go). The prefix_owner read moved with them, because the boundary is about
#   where DATABASE ACCESS happens, not about which calls happen to go through internal/db.
#
# WHAT DELIBERATELY DID NOT MOVE
#   * `db.IsClassTag` — a pure predicate over a string (does this tag name a ROLE, not a node).
#     It touches no database, and putting it behind the boundary would be a boundary over the
#     `db` PACKAGE rather than over the data layer. It is the ONLY `db.` reference left in the
#     five reconciler_*.go files, and row B pins exactly that.
#   * The pass's own AGGREGATE queries were the REMAINDER of step 1 and moved in B530.1
#     (v1.5.286): the subject-set query, the dominant-relay grouping, the per-user count, the
#     rename lookups and the three-statement migration transaction are now store methods that
#     return DOMAIN values (a rule pair, a (relay, count) group, a preference row) — never a
#     *sql.Rows, because handing a row iterator across the boundary is a boundary over the SQL
#     package, not over the data layer. The frozen raw count is therefore ZERO and row C keeps
#     it there.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
[ -f internal/feature/exit_rules/pref_store_b530.go ] || {
  printf 'B530: cannot locate internal/feature/exit_rules/pref_store_b530.go from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

STORE=internal/feature/exit_rules/pref_store_b530.go
# The RENAME pass writes device_rules on purpose (B-rename-rules), so its WRITE lives in its
# own store file — deliberately NOT part of gosurface_reconciler, exactly as
# reconciler_rename.go is not: B341 asserts that the PREFERENCE derivation never writes
# device_rules, so that exclusion is a contract, not an accident of layout. B341 C1 caught
# this file being in the wrong place during B530.1, which is why the split exists.
STORE_FILES="$STORE internal/feature/exit_rules/pref_store_rename_b530.go"
RECON_FILES="internal/feature/exit_rules/reconciler_plan.go internal/feature/exit_rules/reconciler_liveness.go internal/feature/exit_rules/reconciler_run.go internal/feature/exit_rules/reconciler_apply.go internal/feature/exit_rules/reconciler_rename.go"
METHODS="ListAllPrefs GetPref SetPref DeletePref OwnerTagCounts NormalizeTag ListRelayHealth OwnerTagsByPrefix Audit ListRulePairs Username CountPerUserPrefs RuleGroups PrefsForRename HasNodeOwnerRow RenameCandidates MigratePrefRows"
DATA_FNS="SetDeviceExitNodePref|DeleteDeviceExitNodePref|GetDeviceExitNodePref|ListAllDeviceExitNodePrefs|OwnerTagCountsForDeviceRules|NormalizeExitNodeTag|ListExitNodeHealth|AppendAuditLogWithTarget"

hdr "B530 — the reconciler's data layer is one interface, and the remainder is frozen"

# --- A: the boundary exists and is the only production implementation ----------
A_MISS=""
decls=$(grep -cE '^type prefStore interface \{' internal/feature/exit_rules/*.go 2>/dev/null | awk -F: '{s+=$2} END{print s+0}')
[ "$decls" = "1" ] || A_MISS="${A_MISS}prefStore must be declared exactly once, found ${decls}"$'\n'
for m in $METHODS; do
  grep -qE "^[[:space:]]+${m}\(" "$STORE" \
    || A_MISS="${A_MISS}the interface lost ${m}"$'\n'
  grep -qE "^func \(s sqlPrefStore\) ${m}\(" $STORE_FILES \
    || A_MISS="${A_MISS}the SQL implementation lost ${m}()"$'\n'
done
grep -qE '^func \(s \*Service\) prefStore\(\) prefStore \{' "$STORE" \
  || A_MISS="${A_MISS}the (*Service).prefStore() producer is missing — the reconciler has no seam"$'\n'
grep -q 'if s.prefs != nil {' "$STORE" \
  || A_MISS="${A_MISS}the producer does not honour an injected store (the test seam is gone)"$'\n'
if [ -z "$A_MISS" ]; then
  ok "A: prefStore is declared once, implements all seventeen methods (preferences, subject set, aggregation, rename, audit) and is produced by (*Service).prefStore()"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"
fi

# --- B: no db.PACKAGE data call is left in the reconciler ---------------------
B_MISS=""
left=0
for f in $RECON_FILES; do
  n=$(grep -cE "db\\.(${DATA_FNS})\\(" "$f" 2>/dev/null || true)
  left=$((left + ${n:-0}))
done
[ "$left" = "0" ] \
  || B_MISS="${B_MISS}${left} db.<data> call(s) still bypass the store: $(grep -nE "db\\.(${DATA_FNS})\\(" $RECON_FILES | head -4 | tr '\n' ' ')"$'\n'
# the deliberate exclusion is DELIBERATE: the pure predicate must stay visible in the planner
grep -q 'db\.IsClassTag(' internal/feature/exit_rules/reconciler_plan.go \
  || B_MISS="${B_MISS}the planner no longer uses db.IsClassTag — the pure predicate was supposed to stay OUT of the boundary, and its absence means the planner lost a rule"$'\n'
if [ -z "$B_MISS" ]; then
  ok "B: the reconciler makes no db.<data> call of its own (19 sites moved), while the pure db.IsClassTag predicate stays visible in the planner"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the SQL lives in ONE place, and the raw remainder may only shrink ------
C_MISS=""
# Scoped deliberately: B530 step 1 moves the RECONCILER's slice, not the whole package. Other
# files legitimately still call internal/db directly (bulk_add.go, form_my.go, ...) — those are
# the NEXT slices, and this contract must not claim them. What it does claim is exact: the store
# names each function ONCE (the one place the reconciler's data layer lives) and the reconciler
# files name them ZERO times.
for fn in SetDeviceExitNodePref DeleteDeviceExitNodePref GetDeviceExitNodePref \
          ListAllDeviceExitNodePrefs OwnerTagCountsForDeviceRules NormalizeExitNodeTag \
          ListExitNodeHealth AppendAuditLogWithTarget; do
  # CODE only, both comment forms stripped: a comment may legitimately NAME the function
  # it explains (the struct field saying "resolved via NormalizeExitNodeTag" is history,
  # not a call), and a contract that cannot tell code from prose forbids documenting it.
  got=$(sed 's://.*::' "$STORE" 2>/dev/null | grep -c "\b${fn}\b" || true)
  [ "${got:-0}" = "1" ] \
    || C_MISS="${C_MISS}the store names ${fn} ${got} time(s), expected exactly 1"$'\n'
  got=$(sed 's://.*::' $RECON_FILES 2>/dev/null | grep -c "\b${fn}\b" || true)
  [ "${got:-0}" = "0" ] \
    || C_MISS="${C_MISS}the reconciler still NAMES ${fn} (${got} time(s)) — the boundary is the store file"$'\n'
done
RAW_FROZEN=0
raw=0
for f in $RECON_FILES; do
  n=$(grep -cE 's\.dbc\(\)' "$f" 2>/dev/null || true)
  raw=$((raw + ${n:-0}))
done
[ "$raw" -le "$RAW_FROZEN" ] \
  || C_MISS="${C_MISS}the reconciler grew a raw-SQL remainder: ${raw} s.dbc() call sites, frozen at ${RAW_FROZEN} — the aggregate queries are the NEXT slice (B530.1), and a new one must not appear here"$'\n'
if [ -z "$C_MISS" ]; then
  ok "C: every data function is named exactly once (in the store), and the raw-aggregate remainder is at ${raw}/${RAW_FROZEN} — it can only shrink"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"
fi

# --- D: the seam is PROVEN, not asserted --------------------------------------
D_MISS=""
TEST_FILE=internal/feature/exit_rules/reconciler_b530_test.go
[ -f "$TEST_FILE" ] || D_MISS="${D_MISS}${TEST_FILE} is missing — the boundary is not driven by a fake"$'\n'
for sf in $STORE_FILES; do
  git ls-files --error-unmatch "$sf" >/dev/null 2>&1 \
    || D_MISS="${D_MISS}${sf} is NOT tracked by git (trap 11)"$'\n'
done
git ls-files --error-unmatch "$TEST_FILE" >/dev/null 2>&1 \
  || D_MISS="${D_MISS}${TEST_FILE} is NOT tracked by git (trap 11)"$'\n'
for t in TestB530_ApplyTailRunsAgainstAFakeStore TestB530_DryRunWritesNothing \
         TestB530_StaleSkipAuditsWithoutWriting TestB530_ReadsGoThroughTheStore \
         TestB530_1_SubjectSetAndAggregationGoThroughTheStore \
         TestB530_1_RenameMigrationGoesThroughTheStore; do
  grep -q "func ${t}(" "$TEST_FILE" 2>/dev/null \
    || D_MISS="${D_MISS}${TEST_FILE} lost ${t} — the seam is no longer proven"$'\n'
done
if [ -z "$D_MISS" ]; then
  ok "D: six fake-store tests exist (incl. the two B530.1 ones), are tracked, and both store files are tracked"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"
fi

printf '\nB530: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
