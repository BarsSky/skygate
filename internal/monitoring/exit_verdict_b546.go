// exit_verdict_b546.go — B546 (2026-12-01)
//
// ONE VERDICT, TWO SCALES, AND ONE SAMPLE ALLOWED TO FLIP A HEALTH PAGE.
//
// 1. THE SCALES DID NOT MATCH. `headscale.UplinkVerdict` is unknown=0, no=1, yes=2;
// `db.RelayIPv6*` is unknown=-1, no=0, yes=1. The monitor cast between them with
// `int(verdict)` on write and `headscale.UplinkVerdict(column)` on read, so:
//
//	probe YES (2)  → db rejected it («verdict must be -1, 0 or 1 (got 2)») and the
//	                 column kept its old value — every healthy tick logged an error;
//	probe NO  (1)  → stored as db 1 = YES, the OPPOSITE of what was measured;
//	probe ?   (0)  → stored as db 0 = NO — an unmeasured relay accused.
//
// Readers of the column (the page's «без IPv6» count, and the monitor's own fallback
// when a probe fails) then saw the wrong answer. The translation below is the single
// place the two scales meet.
//
// 2. A SINGLE SAMPLE FLIPPED THE PAGE — and B546's answer (one NO is a sample, two in a row
// are a measurement) was still too eager, because the underlying fact is a BURSTY uplink.
// B548 replaced that rule with a WINDOW (see exit_verdict_b548.go): a relay is degraded only
// after three consecutive NO samples, and one YES inside the last hour restores it.
//
// The previous sample was recovered from the evidence line the monitor already stores
// (`exit.v6_probe.<host>` carries the detail of the last completed probe), so the
// confirmation needed no second column and no new timestamp: the column keeps the
// CONFIRMED verdict, the evidence keeps the raw one. B548 keeps that split and moves the
// window into its own key (`exit.v6_samples.<host>`), which is what makes a run of samples —
// rather than a single neighbour — the measurement.
package monitoring

import (
	"skygate/internal/db"
	"skygate/internal/headscale"
)

// relayUplinkToDB is the ONLY writer-side translation between the two tri-states.
func relayUplinkToDB(v headscale.UplinkVerdict) int {
	switch v {
	case headscale.UplinkYes:
		return db.RelayIPv6Yes
	case headscale.UplinkNo:
		return db.RelayIPv6No
	default:
		return db.RelayIPv6Unknown
	}
}

// relayUplinkFromDB is the ONLY reader-side translation. An out-of-range value (a
// column written by some older bug) reads as UNKNOWN, never as an accusation: the
// safe direction for a broken value is the one that changes nothing.
func relayUplinkFromDB(n int) headscale.UplinkVerdict {
	switch n {
	case db.RelayIPv6Yes:
		return headscale.UplinkYes
	case db.RelayIPv6No:
		return headscale.UplinkNo
	default:
		return headscale.UplinkUnknown
	}
}

// effectiveUplinkVerdict was the B546 confirmation rule (hold a lone NO, apply the second
// consecutive one). B548 replaced it with the WINDOW in exit_verdict_b548.go
// (confirmedUplink), because live measurement showed that two consecutive 5-minute samples
// can both land inside one burst of a working uplink — the run, not the neighbour, is the
// measurement.
