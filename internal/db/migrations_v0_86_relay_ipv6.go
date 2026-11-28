// migrations_v0_86_relay_ipv6.go — v0.86 (B538): the relay's IPv6 capability
// becomes a ROW, so the page and the health ladder can answer "does this relay
// actually route IPv6?" without opening an SSH session on every render.
//
// WHY A COLUMN AND NOT A LIVE PROBE ON THE PAGE. The verdict is produced by
// headscale.UplinkProbeCommand over the same transport the route sync uses (see
// internal/headscale/ipv6_uplink.go), and /admin/exit-nodes renders on demand: an
// ssh per relay per page load would make the page's latency a function of four VPSs
// in four countries. The monitor already walks every relay on a timer, so it writes
// the verdict here and the read side is a plain column.
//
// THE TRI-STATE IS THE POINT. `-1` is "not known yet" — a fresh install, a relay
// that was just added, or a probe that could not be read. It must NOT be conflated
// with `0` ("the host positively has no global IPv6 / no v6 default route"), because
// only the positive answer is allowed to change what the relay advertises
// (`::/0` withheld). Folding "unknown" into "no" would strip a working v6 default
// from every relay the moment a probe times out, which is the same class of outage
// the B538 fix exists to prevent, only pointing the other way.
//
//	-1 → unknown   (default; pre-B538 rows and any relay not yet probed)
//	 0 → no IPv6   (a global v6 address is missing OR no v6 default route)
//	 1 → IPv6 yes
package db

import (
	"database/sql"
	"fmt"
)

const relayIPv6ColumnSQL = `ALTER TABLE exit_servers ADD COLUMN IF NOT EXISTS ipv6_uplink INTEGER NOT NULL DEFAULT -1`

// RelayIPv6Unknown is the tri-state value for "not probed yet / unreadable".
const (
	RelayIPv6Unknown = -1
	RelayIPv6No      = 0
	RelayIPv6Yes     = 1
)

// migrateV086PG adds exit_servers.ipv6_uplink on PostgreSQL.
func migrateV086PG(d *sql.DB) error {
	if _, err := d.Exec(relayIPv6ColumnSQL); err != nil {
		return fmt.Errorf("v0.86 exit_servers.ipv6_uplink: %w", err)
	}
	return nil
}

// migrateV086SQLite adds exit_servers.ipv6_uplink on SQLite through the single DDL
// chokepoint (SQLite has no ADD COLUMN IF NOT EXISTS).
func migrateV086SQLite(d *sql.DB) error {
	if err := execSQLiteDDL(d, []string{relayIPv6ColumnSQL}); err != nil {
		return fmt.Errorf("v0.86 exit_servers.ipv6_uplink (sqlite): %w", err)
	}
	return nil
}
