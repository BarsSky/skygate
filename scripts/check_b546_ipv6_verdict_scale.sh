#!/usr/bin/env bash
# check_b546_ipv6_verdict_scale.sh — B546 (2026-12-01)
#
# THE REPORT: «почему постоянно скачет emilia с online до degraded?»
#
# Measured on the live panel and relays:
#
#   exit_node_state_changes: 20:05 degraded → 20:10 online → 20:15 degraded →
#                            20:20 online → 20:25 degraded → 20:30 online  (every tick)
#   journal every healthy tick: B538 store uplink verdict for emilia:
#                            SetExitServerIPv6Uplink: verdict must be -1, 0 or 1 (got 2)
#   stored evidence at 20:33: addr=1 route=1 fwd=1 nat=1 fw6=1 dial=0
#   relay measurement:        an ~11-sample window where EVERY dial failed on two targets,
#                            then 5/5 on all of them minutes later
#
# Two defects, one symptom:
#
#   A. THE SCALES. headscale.UplinkVerdict is unknown=0/no=1/yes=2; db.RelayIPv6* is
#      unknown=-1/no=0/yes=1. The monitor cast between them (`int(verdict)` on write,
#      `headscale.UplinkVerdict(column)` on read), so a YES was REJECTED by the db guard
#      and a NO was stored as YES. The fallback path (probe error) then read db 1 (=yes)
#      back as «no» and degraded a healthy relay.
#   B. NO HYSTERESIS. One bad sample wrote degraded; the next good one wrote online.
#      A health verdict needs a confirmation — and B548 found that B546's own «two in a row»
#      was still too eager for a bursty uplink, so the confirmation is now a WINDOW owned by
#      B548 (see exit_verdict_b548.go).
#
# This contract guards the translation (one place, both directions), that a confirmation is
# applied, and a dial that does not depend on one provider's v6 routing.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
MAP=internal/monitoring/exit_verdict_b546.go
MON=internal/monitoring/exit_node_monitor.go
PROBE=internal/headscale/ipv6_path_b544.go
[ -f "$MAP" ] && [ -f "$MON" ] && [ -f "$PROBE" ] || {
  printf 'B546: cannot locate the verdict sources from %s\n' "$PWD" >&2
  exit 2
}

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B546 — the IPv6 verdict is stored on the right scale, sampled with hysteresis"

# --- A: one translation, both directions, used everywhere --------------------------
A_MISS=""
grep -qF 'func relayUplinkToDB(' "$MAP" \
  || A_MISS="${A_MISS}relayUplinkToDB is missing — the write path would cast again"$'\n'
grep -qF 'func relayUplinkFromDB(' "$MAP" \
  || A_MISS="${A_MISS}relayUplinkFromDB is missing — the read path would cast again"$'\n'
grep -qF 'stored := relayUplinkFromDB(r.IPv6Uplink)' "$MON" \
  || A_MISS="${A_MISS}the monitor still reads the column with a raw cast (db 1 = yes would read as headscale no)"$'\n'
grep -qF 'db.SetExitServerIPv6Uplink(m.DB.Current(), r.Hostname, relayUplinkToDB(effective))' "$MON" \
  || A_MISS="${A_MISS}the store still passes the headscale value straight to the column (a YES is rejected, a NO stored as YES)"$'\n'
if grep -qF 'int(verdict)' "$MON"; then
  A_MISS="${A_MISS}the raw cast int(verdict) is still in the monitor"$'\n'
fi
if grep -qF 'headscale.UplinkVerdict(r.IPv6Uplink)' "$MON"; then
  A_MISS="${A_MISS}the raw cast headscale.UplinkVerdict(column) is still in the monitor"$'\n'
fi
grep -qF 'return db.RelayIPv6Yes' "$MAP" \
  || A_MISS="${A_MISS}the mapping does not name the db scale (a copy of the values would drift)"$'\n'
if [ -z "$A_MISS" ]; then ok "A: headscale↔db tri-states are translated in one place, on both the read and the write path"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: the confirmation rule (OWNED BY B548 SINCE v1.5.299) -----------------------
# B546 introduced `effectiveUplinkVerdict` (hold a lone NO, apply the second consecutive one).
# B548 replaced it with a WINDOW (exit_verdict_b548.go): live measurement showed a bursty uplink
# reaches «two in a row» routinely, so the rule is now «every sample of the last half hour
# answered NO» and the first YES restores. This row therefore asserts what B546 still owns — that
# a confirmation exists, that the monitor applies it, and that the CONFIRMED verdict is what the
# column and the snapshot carry — and names B548 as the owner of the thresholds.
B_MISS=""
grep -qF 'func confirmedUplink(' internal/monitoring/exit_verdict_b548.go \
  || B_MISS="${B_MISS}there is no confirmation function at all — one flaky sample would flip the page again"$'\n'
grep -qF 'V6SampleWindow' internal/monitoring/exit_verdict_b548.go \
  || B_MISS="${B_MISS}the confirmation has no window (a sample count is not a measurement)"$'\n'
grep -qF 'effective := confirmedUplink(sample, nextHistory, stored, requiredRun)' "$MON" \
  || B_MISS="${B_MISS}the monitor does not apply the confirmation rule"$'\n'
grep -qF 'nextHistory := recordV6Sample(history, sample)' "$MON" \
  || B_MISS="${B_MISS}the monitor keeps no sample window — the confirmation has nothing to read"$'\n'
grep -qF 'out[key] = effective' "$MON" \
  || B_MISS="${B_MISS}the snapshot gets the raw sample instead of the confirmed verdict"$'\n'
# The COLUMN keeps the CONFIRMED verdict (what the page's banner and the ladder read);
# the raw sample is kept in the evidence line and the window, so the next tick can decide.
grep -qF 'relayUplinkToDB(effective) == r.IPv6Uplink' "$MON" \
  || B_MISS="${B_MISS}the column no longer tracks the confirmed verdict"$'\n'
grep -qF 'sample %s held at %s' "$MON" \
  || B_MISS="${B_MISS}a held sample is silent in the journal — the operator would see the evidence without the reason"$'\n'
if [ -z "$B_MISS" ]; then ok "B: a confirmation exists and is applied; the column and the snapshot carry the CONFIRMED verdict (thresholds owned by B548)"
else while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"; fi

# --- C: the dial does not depend on one provider ------------------------------------
C_MISS=""
grep -qF 'for u in' "$PROBE" \
  || C_MISS="${C_MISS}the dial has no independent-target loop"$'\n'
for target in '2606:4700:4700::1111' '2001:4860:4860::8888' 'ipv6.google.com'; do
  grep -qF "$target" "$PROBE" || C_MISS="${C_MISS}the dial does not try ${target}"$'\n'
done
# B548 renegotiated this row: the break condition is no longer «curl exited 0» but «both facts
# are known», because the exit status now includes the relay's own TLS handshake — the very
# coupling B548 removed. The invariant this row protects is unchanged: a sample must not pay
# the full timeout three times over.
grep -qF '&& [ "$tls" = "1" ] && break' "$PROBE" \
  || C_MISS="${C_MISS}the dial does not stop once both facts are known (every sample would pay the full timeout)"$'\n'
grep -qF '%{time_connect}' "$PROBE" \
  || C_MISS="${C_MISS}the dial is not proven by curl's connect time — a completed handshake would decide it again (B548)"$'\n'
for forbidden in '-A POSTROUTING' '-I POSTROUTING' 'sysctl -w'; do
  if grep -qF -- "$forbidden" "$PROBE"; then
    C_MISS="${C_MISS}the probe MUTATES the relay ($forbidden)"$'\n'
  fi
done
if [ -z "$C_MISS" ]; then ok "C: the v6 dial asks three independent networks, stops once both facts are known, and measures the connect"; else while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"; fi

# --- D: tests, registration, index --------------------------------------------------
D_MISS=""
for f in internal/monitoring/exit_verdict_b546_test.go; do
  [ -f "$f" ] || D_MISS="${D_MISS}${f} is missing"$'\n'
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || D_MISS="${D_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q 'func TestB546_SingleFlakySampleDoesNotFlipTheState' internal/monitoring/exit_verdict_b546_test.go \
  || D_MISS="${D_MISS}the flapping-row regression test is missing"$'\n'
grep -q '"B546"' scripts/verify_pre_deploy.sh || D_MISS="${D_MISS}verify_pre_deploy.sh does not register B546"$'\n'
git ls-files --error-unmatch scripts/check_b546_ipv6_verdict_scale.sh >/dev/null 2>&1 \
  || D_MISS="${D_MISS}this script is NOT tracked by git"$'\n'
grep -q '^- \*\*B546\*\*' AGENTS.md || D_MISS="${D_MISS}AGENTS.md's block index carries no B546 line"$'\n'
if [ -z "$D_MISS" ]; then
  if OUT=$(go test ./internal/monitoring/ ./internal/headscale/ -run 'TestB546|TestB545' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "D: the flapping-row tests exist and run; catalog + index" ;;
      *) bad "D: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "D: go test exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$D_MISS"
fi

printf '\nB546: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
