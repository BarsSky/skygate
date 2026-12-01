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
// 2. A SINGLE SAMPLE FLIPPED THE PAGE. emilia's IPv6 egress is bursty: measured on the
// relay, a ~2-minute window where every dial failed (both targets, 11 samples) and then
// 5/5 on every target minutes later. With a 5-minute tick and no hysteresis, one bad
// sample wrote `degraded`, the next good one wrote `online`, and the operator watched
// the row flap (transitions at 20:05, 20:10, 20:15, 20:20, 20:25, 20:30 — every tick).
// A health verdict needs hysteresis: one NO is a SAMPLE, two in a row are a MEASUREMENT.
//
// The previous sample is recovered from the evidence line the monitor already stores
// (`exit.v6_probe.<host>` carries the detail of the last completed probe), so the
// confirmation needs no second column and no new timestamp: the column keeps the
// CONFIRMED verdict, the evidence keeps the raw one.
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

// effectiveUplinkVerdict answers what should be RECORDED and reported, given this
// tick's sample, the stored (confirmed) verdict, and the previous sample.
//
// A NO that the previous sample does not confirm is held back: the caller still stores
// the raw evidence, so the next tick can confirm it; a single flaky dial no longer flips
// a working relay's health. The column therefore means «confirmed», which is what the
// page's banner and the route ladder read.
func effectiveUplinkVerdict(probed, stored, prevSample headscale.UplinkVerdict) headscale.UplinkVerdict {
	if probed == headscale.UplinkNo && prevSample != headscale.UplinkNo {
		// Health hysteresis, the same shape B273 chose for route approval.
		return stored
	}
	return probed
}
