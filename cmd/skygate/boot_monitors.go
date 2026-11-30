// boot_monitors.go — B526 (2026-11-27): boot phases lifted out of main().
//
// main() was a 2 272-line function: the boot sequence read as one script, so nobody
// could see where it stuck (B269 added `startup: phase=` lines for exactly that
// reason). Each phase moves here VERBATIM, taking the names it already used, so a
// reader can follow main() as a list of steps. Keep the bodies unrewritten.
package main

import (
	"context"
	"log"
	"skygate/internal/feature/healthz"

	"skygate/internal/config"
	"skygate/internal/db"
	adminsvc "skygate/internal/feature/admin"
	"skygate/internal/handlers"
	"skygate/internal/headscale"
	"skygate/internal/headscale_version"
	"skygate/internal/monitoring"
)

// startHeadscaleUpdateMonitor asks the RUNNING headscale what version it is (B297) and,
// when polling is enabled, wires the version monitor into the app and the bot.
func (b bootCtx) startHeadscaleUpdateMonitor() {
	// B542 — the declaration now has a home in the database, so the last detected
	// version survives a restart and a probe that cannot answer. The ENV value still
	// wins when set (the operator's explicit word), which is why the resolution is one
	// pure function instead of an if-chain here.
	envPin := b.cfg.HeadscaleVersionPin
	storedPin, storedSrc := b.headscaleVersionPinFromDB()
	declared, declaredSource := headscale_version.ResolveDeclaredPin(envPin, storedPin, storedSrc)
	if declaredSource != headscale_version.PinSourceEnv && declaredSource != headscale_version.PinSourceNone {
		log.Printf("headscale-version: declaration comes from the database (%s): %q", declaredSource, declared)
	}
	hsVer := b.hs.DetectServerVersion(b.ctx)
	if hsVer.Found() {
		log.Printf("headscale-version: running headscale is %s (via %s)", hsVer.Version, hsVer.Via)
		// B495: the capability table, so the journal answers "can this daemon do X" without anybody
		// re-deriving it from a version number. TD-5/RR-5 (per-user DNS) is gated on ExtraRecords.
		log.Printf("headscale-capabilities: %s", headscale.CapabilitiesFor(hsVer.Version).Summary())
		if declared != "" &&
			headscale_version.CompareSemver(hsVer.Version, declared) != 0 {
			log.Printf("headscale-version: MISMATCH — the declared version (%s) is %q but the daemon answered %s; the DETECTED version is used for the update comparison",
				declaredSource, declared, hsVer.Version)
		}
		// B542: the panel writes the AUTO declaration itself — but only when the
		// operator has not spoken (env or a manual pin).
		declared = b.persistAutoVersionPin(hsVer.Version, declared, declaredSource)
	} else {
		log.Printf("headscale-version: could not detect the running headscale (%s) — falling back to the declared version %q (source %s)",
			hsVer.Reason(), declared, declaredSource)
	}
	if b.cfg.HeadscalePollInterval > 0 {
		hsMon := headscale_version.NewMonitor(b.db.DB, declared, b.app.Notifier)
		hsMon.CheckEvery = b.cfg.HeadscalePollInterval
		// B297: re-probe on every tick (and once immediately in Start), so a
		// headscale upgrade is reflected without a skygate restart. The monitor
		// keeps the declaration for display and reports the mismatch.
		hsMon.DeclaredPin = declared
		hsMon.VersionProbe = b.hs.VersionProbe
		hsMon.Start(b.ctx)
		b.app.HeadscaleUpdateMonitor = hsMon
		// 2026-07-20: v0.20.0 — also wire the
		// monitor to the bot so /headscale renders
		// the same status the /admin/headscale
		// page does. b.rn was hoisted out of the
		// Telegram block above so this call is
		// in scope.
		b.rn.SetHeadscaleUpdateMonitor(hsMon)
		// B297: alerts no longer REQUIRE the pin — the probe supplies the running
		// version, and the pin is only the fallback for a host whose headscale
		// cannot be asked. Say which of the two is in charge.
		if hsVer.Found() {
			log.Printf("📡 headscale-update-monitor: polling every %s, running headscale %s (detected via %s; SKYGATE_HEADSCALE_VERSION_PIN=%q is only the fallback)",
				b.cfg.HeadscalePollInterval, hsVer.Version, hsVer.Via, b.cfg.HeadscaleVersionPin)
		} else {
			log.Printf("📡 headscale-update-monitor: polling every %s, version UNDETECTED — falling back to SKYGATE_HEADSCALE_VERSION_PIN=%q (set it to enable alerts)",
				b.cfg.HeadscalePollInterval, b.cfg.HeadscaleVersionPin)
		}
	} else {
		log.Printf("📡 headscale-update-monitor: disabled (SKYGATE_HEADSCALE_POLL_INTERVAL=0). /admin/headscale still works as a manual look-up.")
	}
}

// startExitNodeMonitor builds and starts the exit-node health monitor and hands it to the
// admin service (/admin/exit-nodes reads its snapshot). Interval 0 keeps the monitor OFF on
// purpose: Start() re-defaults 0 to five minutes, which used to hold the SQLite write lock
// at exactly the moment the first page request arrived (v0.32.13).
func startExitNodeMonitor(ctx context.Context, cfg *config.Config, d *db.ResettableDB, app *handlers.App, adminSvc *adminsvc.Service) {
	exitMon := &monitoring.ExitNodeMonitor{
		DB:           d,
		HS:           app.HS,
		Notifier:     app.Notifier,
		CheckEvery:   cfg.ExitNodeCheckInterval,
		OfflineAfter: cfg.ExitNodeOfflineAfter,
		OnStartup:    cfg.ExitNodeOnStartup,
		// v0.14.1: when true, the monitor's per-tick path
		// also calls db.SyncNodesFromHeadscale so new
		// exit-nodes appear in /admin/exit-nodes and the
		// bot's /exit_nodes without an admin button click.
		// Off by default; the explicit
		// /admin/devices "Sync from headscale" button is
		// still the recommended path.
		AutoSync: cfg.ExitNodeAutoSync,
	}
	// 2026-07-31: v0.32.13 — gate exitMon.Start on
	// cfg.ExitNodeCheckInterval > 0. Pre-fix the monitor
	// was always started; its Start() does an immediate
	// pre-tick (cfg.ExitNodeOnStartup defaults to true)
	// that calls m.tick() which lists every node in
	// headscale and writes rows to exit_node_health,
	// holding the SQLite WAL write lock for several
	// seconds at the worst possible time (right when the
	// first /admin/exit-nodes request arrived). The "off"
	// / "0" sentinel for SKYGATE_EXIT_NODE_CHECK_INTERVAL
	// didn't actually disable anything because Start()
	// re-defaults CheckEvery to 5min when it's 0. The
	// fix: skip Start() entirely when the operator has
	// set ExitNodeCheckInterval to a non-positive value
	// (0 / off). The /admin/exit-nodes page still works
	// from the DB; the monitor is just disabled.
	if cfg.ExitNodeCheckInterval > 0 {
		exitMon.Start(ctx)
	} else {
		log.Printf("exit-node-monitor: SKYGATE_EXIT_NODE_CHECK_INTERVAL=0/off, skipping startup")
	}
	// refactor-v0.30 Phase B step 3b.3 (2026-07-29):
	// exit-nodes admin handlers moved to feature/admin;
	// the monitor is wired there now. The App field is
	// removed once admin_exit_nodes.go is deleted.
	adminSvc.ExitNodeMonitor = exitMon
}

// startDBHealthSampler starts the DB-health sampler (B271: its queries are dialect-specific)
// and wires it into the healthz service. The sampler is RETURNED: main() owns the defer,
// because a defer inside this helper would stop the sampler the moment it returned.
func startDBHealthSampler(d *db.ResettableDB, app *handlers.App, dialect string, svc *healthz.Service) *healthz.Sampler {
	dbHealthCfg := healthz.DefaultDBHealthConfig()
	dbHealthCfg.Notifier = schedulerNotifierSink(app.Notifier)
	// B271: the collector's queries are dialect-specific. Without this the
	// PostgreSQL catalog queries (pg_is_in_recovery, pg_database_size,
	// pg_stat_user_tables, pg_current_wal_lsn) ran against SQLite every 30 s
	// and produced five "SQL logic error: no such function" entries per tick
	// (live: the aro host, 2026-09-19) — a permanently degraded DB-health
	// badge on a healthy install.
	dbHealthCfg.Dialect = dialect
	dbHealthSampler := healthz.NewDBHealthSampler(dbHealthCfg, d)
	dbHealthSampler.Start()
	svc.DBHealthSampler = dbHealthSampler
	svc.DBHealthSrc = d
	log.Printf("db-health: started (interval=%s, query-timeout=%s, dialect=%s)",
		dbHealthCfg.Interval,
		dbHealthCfg.QueryTimeout,
		dbHealthCfg.Dialect)
	return dbHealthSampler
}
