#!/usr/bin/env bash
# check_b548_ipv6_dial_client_path.sh — B548 (2026-12-02)
#
# THE REPORT: «Зачем убирать emilia у телефонов в приложении — это неверное решение, узел
# работал и надо было решить ситуацию что он постоянно скачет для skygate, а ты предлагаешь
# убрать». The operator is right: emilia served the phones the whole time. What flapped was
# skygate's OPINION of it, and the reason is in the evidence the panel itself stored:
#
#   exit.v6_probe.emilia  addr=1 route=1 fwd=1 nat=1 fw6=1 dial=0     ← every tick
#   exit.mtu_probe.emilia ifmtu=1500 pmtu6=1456 probing=0 clamp4=0 clamp6=0     (B547)
#
# `dial` was `curl -6 https://<target>/` exiting 0 — a COMPLETE DNS+TCP+TLS+HTTP exchange on
# the RELAY's OWN path. That path is 1456 bytes while the interface says 1500 and
# `tcp_mtu_probing` is 0, so a full-size ClientHello is dropped upstream, no ICMPv6
# Packet-Too-Big comes back, and the handshake stalls to the timeout on a relay whose CLIENTS
# are perfectly served — a Tailscale client's packets enter the tunnel at MTU 1280 and never
# reach that cliff. So the probe was not measuring the client path at all; it was measuring
# the relay's egress and calling the answer «this exit node has no IPv6».
#
# The block, and what this contract guards:
#
#   A. `dial` is the TCP CONNECT (proven by curl's own %{time_connect}), not a completed
#      handshake; the handshake is a SEPARATE, REPORTED piece (`tls`), so nothing is hidden;
#   B. `tls` is INFORMATIONAL: it is not in the verdict ladder and never in Missing(), which
#      is asserted behaviourally (every dial×tls combination) as well as structurally;
#   C. the piece is reported where the operator looks — the stored evidence line and one
#      journal line per transition — because B545's lesson cuts both ways: an unreported
#      mechanism is one nobody can fix;
#   D. the older evidence lines already in global_settings (no `tls` key) still read, and
#      «no curl / no route» still means UNMEASURED, not NO (B538's rule);
#   E. tests, registration, block index and the docs.
set -uo pipefail
if [ -f "$(dirname "$0")/../cmd/skygate/main.go" ]; then
  cd "$(dirname "$0")/.." || exit 1
elif [ -n "${SKYGATE_REPO:-}" ] && [ -f "$SKYGATE_REPO/cmd/skygate/main.go" ]; then
  cd "$SKYGATE_REPO" || exit 1
fi
PROBE=internal/headscale/ipv6_path_b544.go
MON=internal/monitoring/exit_node_monitor.go
TEST=internal/headscale/ipv6_path_b548_test.go
MTEST=internal/monitoring/exit_verdict_b548_test.go
for f in "$PROBE" "$MON" "$TEST" "$MTEST" scripts/verify_pre_deploy.sh AGENTS.md; do
  [ -f "$f" ] || { printf 'B548: cannot locate %s from %s\n' "$f" "$PWD" >&2; exit 2; }
done

PASS=0; FAIL=0; SKIP=0
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; PASS=$((PASS+1)); }
bad()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; FAIL=$((FAIL+1)); }
skip() { printf '\033[33mSKIP\033[0m %s\n' "$*"; SKIP=$((SKIP+1)); }
hdr()  { printf '\n\033[1m%s\033[0m\n' "$*"; }

hdr "B548 — the v6 dial measures the CLIENT path; the relay's own TLS is informational"

# --- A: dial = TCP connect, reported; tls = handshake, reported ---------------------
A_MISS=""
grep -qF '%{time_connect}' "$PROBE" \
  || A_MISS="${A_MISS}the probe does not ask curl for the connect time — «did it connect» would still be judged by curl's exit status"$'\n'
grep -qF 'conn=${out##* }' "$PROBE" \
  || A_MISS="${A_MISS}the connect time is not extracted from curl's write-out"$'\n'
grep -qF 'case "$conn" in ""|0.000000) ;; *) dial=1 ;; esac' "$PROBE" \
  || A_MISS="${A_MISS}dial is not set from the connect time (a completed handshake decides the client path again)"$'\n'
grep -qF 'case "$code" in 2??|3??) tls=1 ;; esac' "$PROBE" \
  || A_MISS="${A_MISS}the handshake piece is not derived from the HTTP status"$'\n'
grep -qF 'tls=2' "$PROBE" \
  || A_MISS="${A_MISS}tls has no «not measured» value — an unasked piece would read as a failure"$'\n'
grep -qF 'tls=$tls' "$PROBE" \
  || A_MISS="${A_MISS}the detail line does not report tls (the mechanism would be invisible)"$'\n'
# The OLD coupling must be gone, in both spellings it could come back as.
if grep -qF '&& { dial=1; break; }' "$PROBE"; then
  A_MISS="${A_MISS}the dial is still set from a completed curl run (the B548 defect)"$'\n'
fi
if grep -qF 'if curl -6 -sS -m 3 -o /dev/null --fail' "$PROBE"; then
  A_MISS="${A_MISS}the probe is back on curl's exit status"$'\n'
fi
for forbidden in '-A POSTROUTING' '-I POSTROUTING' 'sysctl -w'; do
  if grep -qF -- "$forbidden" "$PROBE"; then
    A_MISS="${A_MISS}the probe MUTATES the relay ($forbidden) — it must stay read-only"$'\n'
  fi
done
if [ -z "$A_MISS" ]; then ok "A: dial is the TCP connect, tls is the handshake, both are reported, the probe stays read-only"
else while IFS= read -r l; do [ -n "$l" ] && bad "A: $l"; done <<< "$A_MISS"; fi

# --- B: tls is informational — structurally and behaviourally -----------------------
B_MISS=""
grep -qF 'PathTLS IPv6PathCheck = "tls"' "$PROBE" \
  || B_MISS="${B_MISS}the PathTLS piece is not defined"$'\n'
# The ladder is SIX pieces. Count PathTLS in CODE only (comment lines stripped — the file's
# whole style is «explain every piece», so comments legitimately name it): one hit is the
# declaration, a second one means the piece joined Missing(), hasAllPathPieces or
# verdictFromPieces. Counting raw lines instead would fail on a comment, which is a fact
# about the prose, not about the verdict.
b_lines=$(grep -v '^[[:space:]]*//' "$PROBE" | grep -c 'PathTLS' || true)
if [ "${b_lines:-0}" -ne 1 ]; then
  B_MISS="${B_MISS}PathTLS appears in ${b_lines:-0} code line(s), expected 1 (the declaration) — a second site means it joined the verdict ladder"$'\n'
fi
grep -qF 'order := []IPv6PathCheck{PathAddr, PathRoute, PathForward, PathNAT66, PathForward6, PathDial}' "$PROBE" \
  || B_MISS="${B_MISS}Missing() no longer lists exactly the six client-path pieces"$'\n'
for want in 'Missing()' 'Pieces[PathTLS]' 'TLSNeverMovesTheVerdict' 'HealthyPathWithBrokenRelayTLS'; do
  grep -qF "$want" "$TEST" || B_MISS="${B_MISS}the test file does not pin $want"$'\n'
done
if [ -z "$B_MISS" ]; then
  if OUT=$(go test ./internal/headscale/ -run 'TestB548' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "B: tls is informational — outside Missing(), outside the ladder, and every dial×tls combination proves it" ;;
      *) bad "B: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "B: go test -run TestB548 exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "B: $l"; done <<< "$B_MISS"
fi

# --- C: the mechanism is REPORTED (evidence line + one journal line per transition) --
C_MISS=""
grep -qF 'headscale.PathTLS' "$MON" \
  || C_MISS="${C_MISS}the monitor never looks at the tls piece — the operator would see a relay stop flapping and never learn why it used to"$'\n'
grep -qF 'B548' "$MON" \
  || C_MISS="${C_MISS}the monitor writes no B548 journal line"$'\n'
grep -qF 'ev.Pieces[headscale.PathDial] == 1' "$MON" \
  || C_MISS="${C_MISS}the journal line does not require a working connect (it would also fire when nothing connected)"$'\n'
grep -qF 'verdict stays %s' "$MON" \
  || C_MISS="${C_MISS}the journal line does not state that the verdict stands (a reader would take it for a degradation)"$'\n'
if [ -z "$C_MISS" ]; then
  if OUT=$(go test ./internal/monitoring/ -run 'TestB548' -count=1 2>&1); then
    case "$OUT" in
      *"ok  "*) ok "C: the fragile handshake is reported once per transition and never changes the verdict" ;;
      *) bad "C: go test printed no ok line: ${OUT}" ;;
    esac
  else
    rc=$?
    bad "C: go test -run TestB548 (monitoring) exited ${rc}: ${OUT}"
  fi
else
  while IFS= read -r l; do [ -n "$l" ] && bad "C: $l"; done <<< "$C_MISS"
fi

# --- D: the VERDICT is a window, not a sample ---------------------------------------
# The half B548 exists for: a 5-minute tick samples a bursty uplink at random, so B546's «two in
# a row» was reached routinely and the row kept alternating (the operator: «постоянно скачет»).
# The refinement inside the same block: HOW LONG a run must be depends on WHAT is missing — a
# missing address/route is a capability fact (two samples), availability is judged over the hour.
WINDOW=internal/monitoring/exit_verdict_b548.go
W_MISS=""
[ -f "$WINDOW" ] || W_MISS="${W_MISS}${WINDOW} is missing (the window has no owner)"$'\n'
grep -qF 'func confirmedUplink(' "$WINDOW" \
  || W_MISS="${W_MISS}confirmedUplink is missing — the verdict would follow a single sample again"$'\n'
grep -qF 'func recordV6Sample(' "$WINDOW" \
  || W_MISS="${W_MISS}recordV6Sample is missing — nothing would remember the samples"$'\n'
grep -qF 'func V6SamplesKey(host string) string {' "$WINDOW" \
  || W_MISS="${W_MISS}V6SamplesKey is missing (writer and reader would drift)"$'\n'
grep -qF 'case headscale.UplinkYes:' "$WINDOW" \
  || W_MISS="${W_MISS}an unmeasured sample is not excluded from the window (a failed probe would count as a failure)"$'\n'
grep -qF 'if strings.Contains(history, "y") {' "$WINDOW" \
  || W_MISS="${W_MISS}one YES inside the window no longer restores the relay — a burst that ended would keep it degraded"$'\n'
grep -qF 'if len(history) >= requiredRun {' "$WINDOW" \
  || W_MISS="${W_MISS}the accusation no longer requires a full run — a short silence would degrade a working relay"$'\n'
grep -qF 'V6StaticRun = 2' "$WINDOW" \
  || W_MISS="${W_MISS}there is no short run for a STATIC absence (no address / no route) — a relay that cannot possibly serve v6 would wait for an hour"$'\n'
grep -qF 'requiredRun := V6StaticRun' "$MON" \
  || W_MISS="${W_MISS}the monitor does not choose the run from what is missing"$'\n'
grep -qF 'if pathPieceOK(ev.Pieces, headscale.PathAddr) && pathPieceOK(ev.Pieces, headscale.PathRoute) {' "$MON" \
  || W_MISS="${W_MISS}the monitor does not slow the run down when the address and route ARE present (a bursty uplink would flip again)"$'\n'
grep -qF 'nextHistory := recordV6Sample(history, sample)' "$MON" \
  || W_MISS="${W_MISS}the monitor does not keep the window"$'\n'
grep -qF 'db.SetGlobalSetting(m.DB.Current(), V6SamplesKey(r.Hostname), nextHistory)' "$MON" \
  || W_MISS="${W_MISS}the window is not persisted (a deploy would reset the confirmation)"$'\n'
grep -qF 'effective := confirmedUplink(sample, nextHistory, stored, requiredRun)' "$MON" \
  || W_MISS="${W_MISS}the monitor decides from something other than the window"$'\n'
grep -qF 'func TestB548_BurstyUplinkStaysOnline' "$MTEST" \
  || W_MISS="${W_MISS}no test reproduces the operator's bursty row"$'\n'
grep -qF 'func TestB548_SustainedSilenceDegrades' "$MTEST" \
  || W_MISS="${W_MISS}no test proves a genuinely silent relay is still accused"$'\n'
grep -qF 'func TestB548_StaticAbsenceTakesTheShortRun' "$MTEST" \
  || W_MISS="${W_MISS}no test proves a relay with no v6 address is still accused quickly"$'\n'
grep -qF 'func TestB548_AvailablePathKeepsTheLongRun' "$MTEST" \
  || W_MISS="${W_MISS}no test separates «availability failing» from «capability missing»"$'\n'
if [ -z "$W_MISS" ]; then ok "D: the verdict is a persisted one-hour window — a burst holds it; a static absence (no address / no route) takes a ten-minute run"
else while IFS= read -r l; do [ -n "$l" ] && bad "D: $l"; done <<< "$W_MISS"; fi

# --- E: old evidence still reads; unmeasured is still unmeasured ---------------------
D_MISS=""
grep -qF 'func TestB548_OldEvidenceWithoutTLSStillReads' "$TEST" \
  || D_MISS="${D_MISS}no test keeps the pre-B548 evidence lines readable"$'\n'
grep -qF 'func TestB548_NoCurlStaysUnmeasured' "$TEST" \
  || D_MISS="${D_MISS}no test keeps «curl absent / no route» at unknown"$'\n'
grep -qF 'if [ "$dial" = "1" ] && [ "$tls" = "2" ]; then tls=0; fi' "$PROBE" \
  || D_MISS="${D_MISS}a reachable path does not settle tls, so the page could not distinguish «fragile» from «not measured»"$'\n'
if [ -z "$D_MISS" ]; then ok "E: pre-B548 evidence lines still read, and an unmeasured path still never withdraws ::/0"
else while IFS= read -r l; do [ -n "$l" ] && bad "E: $l"; done <<< "$D_MISS"; fi

# --- F: registration, block index, docs ---------------------------------------------
E_MISS=""
for f in "$TEST" "$MTEST" "$WINDOW" scripts/check_b548_ipv6_dial_client_path.sh; do
  git ls-files --error-unmatch "$f" >/dev/null 2>&1 \
    || E_MISS="${E_MISS}${f} is NOT tracked by git (trap 11)"$'\n'
done
grep -q '"B548"' scripts/verify_pre_deploy.sh \
  || E_MISS="${E_MISS}verify_pre_deploy.sh does not register B548"$'\n'
grep -q '^- \*\*B548\*\*' AGENTS.md \
  || E_MISS="${E_MISS}AGENTS.md's block index carries no B548 line"$'\n'
grep -q 'B548' docs/LESSONS.md \
  || E_MISS="${E_MISS}docs/LESSONS.md carries no B548 entry (the next reader will re-learn it from a flapping page)"$'\n'
if grep -q 'B548' docs/ROADMAP.md; then :; else
  E_MISS="${E_MISS}docs/ROADMAP.md has no v1.5.299/B548 line"$'\n'
fi
if [ -z "$E_MISS" ]; then ok "F: the window, both test files and this script are tracked; the catalog and the block index know B548; LESSONS + ROADMAP carry it"
else while IFS= read -r l; do [ -n "$l" ] && bad "F: $l"; done <<< "$E_MISS"; fi

printf '\nB548: %d pass, %d fail, %d skip\n' "$PASS" "$FAIL" "$SKIP"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
