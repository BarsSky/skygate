#!/usr/bin/env bash
# check_b530_prefix_settings.sh
#
# 2026-11-29 (B530 step 2) — prefixowner's second half of "a narrow data-layer boundary".
#
# Step 1 (v1.5.284) moved the exit_rules reconciler's data layer behind prefStore. This step
# moves the OTHER named package, and again ONE concern rather than the package: the operator's
# GLOBAL OVERRIDE lives in operations against `global_settings` — read the value, write it, read
# WHEN it was written — and all three are reached from the assignment pass and the panel. That is
# the state an operator changes and the state a test wants to script.
#
# WHAT MOVED
#   `settingsStore` (settings_store_b530.go): Get / Set / UpdatedAt. Get and Set delegate to
#   internal/db; UpdatedAt carries the raw `SELECT ... updated_at` statement VERBATIM from
#   ForceRelaySetAt — the rule is where the DATA ACCESS happens, not which package it calls.
#   ForceRelay / SetForceRelay / ForceRelaySetAt became one-line adapters, and the 6-hour
#   warning throttle (`overrideWarnedRecently`) reads the stored timestamp through the door.
#
# WHAT DID NOT MOVE
#   The assignment ENGINE's reads (`LoadClaims`, `LoadExisting`, `WouldBeAssignmentsWithoutForce`)
#   are a different concern: they answer "what would the engine write", not "what did the
#   operator set". This contract therefore pins the SETTINGS access, and row C freezes the
#   engine's own `global_settings` access at ZERO (it never had any — it reads other tables), so
#   the claim cannot drift.
#
# WHERE IT SKIPS: nowhere — everything here is a source contract.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
[ -f internal/prefixowner/settings_store_b530.go ] || {
  printf 'B530.2: cannot locate internal/prefixowner/settings_store_b530.go from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

STORE=internal/prefixowner/settings_store_b530.go
PKG_FILES=$(git ls-files 'internal/prefixowner/*.go' | grep -v '_test.go' | tr '\n' ' ')
OTHER_FILES=$(for f in $PKG_FILES; do [ "$f" = "$STORE" ] || echo "$f"; done)

hdr "B530.2 — the operator override is one door, and the engine's reads are untouched"

# --- A: the door exists and the adapters are adapters --------------------------
A_MISS=""
decls=$(grep -cE '^type settingsStore interface \{' internal/prefixowner/*.go 2>/dev/null | awk -F: '{s+=$2} END{print s+0}')
[ "$decls" = "1" ] || A_MISS="${A_MISS}settingsStore must be declared exactly once, found ${decls}"$'\n'
for m in Get Set UpdatedAt GetManyPrefix; do
  grep -qE "^[[:space:]]+${m}\(" "$STORE" || A_MISS="${A_MISS}the interface lost ${m}"$'\n'
  grep -qE "^func \(s dbSettings\) ${m}\(" "$STORE" || A_MISS="${A_MISS}the DB implementation lost ${m}()"$'\n'
done
grep -q 'return forceRelayFrom(dbSettings{d: d})' internal/prefixowner/prefixowner.go \
  || A_MISS="${A_MISS}ForceRelay is no longer a one-line adapter over the door"$'\n'
grep -q 'return setForceRelayFrom(dbSettings{d: d}, relay)' internal/prefixowner/prefixowner.go \
  || A_MISS="${A_MISS}SetForceRelay is no longer a one-line adapter over the door"$'\n'
grep -q 'return forceRelaySetAtFrom(dbSettings{d: d})' internal/prefixowner/reservation_b360.go \
  || A_MISS="${A_MISS}ForceRelaySetAt is no longer a one-line adapter over the door"$'\n'
grep -q 'func overrideWarnedRecently(st settingsStore, now time.Time) bool' "$STORE" \
  || A_MISS="${A_MISS}the warning throttle does not read the stored timestamp through the door"$'\n'
if [ -z "$A_MISS" ]; then
  ok "A: settingsStore is declared once, dbSettings implements all four methods, and the three exported functions are adapters"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"
fi

# --- B: no direct settings access is left outside the store -------------------
B_MISS=""
for f in $OTHER_FILES; do
  # CODE only, both comment forms stripped: the doc comments legitimately explain the move
  hits=$(sed 's://.*::' "$f" 2>/dev/null | grep -cE 'db\.(Get|Set)GlobalSetting\(|FROM global_settings' || true)
  [ "${hits:-0}" = "0" ] \
    || B_MISS="${B_MISS}${f} still reaches global_settings directly (${hits} code line(s)) — the door is the store file"$'\n'
done
if [ -z "$B_MISS" ]; then
  ok "B: no file outside the store reaches global_settings directly (db.Get/SetGlobalSetting and the raw SELECT are behind the door)"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the store is the ONE place, and the engine never touches settings ------
C_MISS=""
# The store owns THREE statements, and the counts say which: two delegations to internal/db
# (the getter and the setter) and TWO raw statements — the `updated_at` read and the
# `relay_apply_state:%` batch. A fourth statement would need a deliberate edit here.
for spec in 'db.GetGlobalSetting:1' 'db.SetGlobalSetting:1' 'FROM global_settings:2'; do
  pat="${spec%:*}"
  want="${spec##*:}"
  got=$(sed 's://.*::' "$STORE" 2>/dev/null | grep -cF "$pat" || true)
  [ "${got:-0}" = "$want" ] \
    || C_MISS="${C_MISS}the store names '${pat}' ${got} time(s), expected exactly ${want}"$'\n'
done
# The assignment ENGINE (LoadClaims/LoadExisting/Save/Prune) must not have started reading
# global_settings as a side effect of this refactor.
engine=$(grep -lE '^func (LoadClaims|LoadExisting|Save|Prune)\(' internal/prefixowner/*.go 2>/dev/null | tr '\n' ' ')
for f in $engine; do
  hits=$(sed 's://.*::' "$f" 2>/dev/null | grep -c 'global_settings' || true)
  [ "${hits:-0}" = "0" ] \
    || C_MISS="${C_MISS}${f} mixes the assignment engine with global_settings — the two concerns just got separated and must stay separated"$'\n'
done
if [ -z "$C_MISS" ]; then
  ok "C: the store is the single place that names the settings operations, and the assignment engine touches no global setting"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"
fi

# --- D: the door is PROVEN by tests ------------------------------------------
D_MISS=""
TEST_FILE=internal/prefixowner/settings_store_b530_test.go
[ -f "$TEST_FILE" ] || D_MISS="${D_MISS}${TEST_FILE} is missing — the door is not driven by a fake"$'\n'
git ls-files --error-unmatch "$STORE" >/dev/null 2>&1 \
  || D_MISS="${D_MISS}${STORE} is NOT tracked by git (trap 11)"$'\n'
git ls-files --error-unmatch "$TEST_FILE" >/dev/null 2>&1 \
  || D_MISS="${D_MISS}${TEST_FILE} is NOT tracked by git (trap 11)"$'\n'
for t in TestB530P_ForceRelayTrimsAndSurvivesAReadError TestB530P_SetForceRelayTrims \
         TestB530P_ForceRelaySetAtUsesTheDoor TestB530P_WarnThrottleReadsThroughTheDoor \
         TestB530P_NoOverrideMeansEmpty TestB530P_ProvenRelaysReadThroughTheDoor; do
  grep -q "func ${t}(" "$TEST_FILE" 2>/dev/null \
    || D_MISS="${D_MISS}${TEST_FILE} lost ${t} — the door is no longer proven"$'\n'
done
if [ -z "$D_MISS" ]; then
  ok "D: six fake-store tests exist, are tracked, and the store is tracked"
else
  while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"
fi

printf '\nB530.2: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
