// routes_admin_database.go — B528 step 11 (2026-11-29): the /admin/database family.
//
// registerRoutes() is a BUDGETED function (B525) and a 1 000-line route table is read by
// nobody: a reader cannot find the endpoint they care about. This family moves here
// VERBATIM — 13 registrations in TWO runs of routes.go: the page (B195), the cross-backend
// conversion (SQLite <-> PostgreSQL), Test Connection + Edit DSN (B197), "apply the
// defaults" (B373), the Patroni failover and its rollback (B219/B220), and the six-
// registration migrate workflow (B198: the page, the POST, the SSE stream, the run view,
// cancel and rollback — B214).
//
// The two runs are separated in the original by the dbmigrate WIRING, and that wiring did
// NOT travel: it is not a route, it stays in registerRoutes by design, and it builds the
// service this registry receives as its fourth parameter — `migrateSvc`, which four of the
// thirteen registrations use. The parameter list is therefore compiler-derived:
// (mux, authMW, adminSvc, migrateSvc).
//
// The comments travel with their routes because the route string does not explain why a
// control exists: convert is a CROSS-BACKEND operation distinct from the host migration
// below it, "apply the defaults" exists so the operator does not compose a DSN template by
// hand, and failover is Patroni plumbing whose rollback reads what the failover wrote.
package main

import (
	"net/http"

	"skygate/internal/dbmigrate"
	adminsvc "skygate/internal/feature/admin"
)

// registerAdminDatabaseRoutes registers the /admin/database family: the page, the seven
// writes behind it and the migrate workflow.
func registerAdminDatabaseRoutes(mux *http.ServeMux, authMW func(http.Handler) http.Handler, adminSvc *adminsvc.Service, migrateSvc *dbmigrate.MigrationService) {
	// v1.5.0+ / B195 — /admin/database (DB management, Phase 1.1 read-only).
	// The page renders the live DSN (from env), the desired DSN
	// (from cluster_database), and a quick reachability probe.
	// See internal/feature/admin/database.go for the handler
	// + doc comments and docs/ha.md for
	// the full design (D3, D8).
	mux.Handle("GET /admin/database", authMW(http.HandlerFunc(adminSvc.GetAdminDatabase)))
	// 2026-09-28 — the cross-BACKEND conversion (SQLite ↔ PostgreSQL).
	// Distinct from the "migrate to a new host" workflow below, which
	// stays inside PostgreSQL. The handler opens the target through
	// db.OpenIsolated so a second connection cannot change the dialect
	// the running process branches on, and it renders the per-table
	// report on the same page instead of redirecting.
	mux.Handle("POST /admin/database/convert", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseConvert)))
	// v1.5.0+ / B197 — Phase 1.2: Test Connection + Edit DSN.
	// Test is non-persistent (just probes the DSN and
	// re-renders with the latency). Edit writes
	// cluster_database + audit_log. Both are no-ops on the
	// live skygate process until the Phase 3.1 watchdog
	// (skygate-watchdog) lands — until then the operator
	// must restart the container to apply.
	mux.Handle("POST /admin/database/test", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseTest)))
	mux.Handle("POST /admin/database/edit", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseEdit)))
	// B373 — "apply the defaults" for cluster_database.dsn_template: composes the
	// template from the DSN THIS process runs on (the database a standby must
	// mirror), with %s in the HOST position and no password. Reached from the hint
	// cards on /admin/database and /admin/cluster (the latter passes ?next=).
	mux.Handle("POST /admin/database/apply-default", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseApplyDefault)))
	// v1.5.0+ / B219 — Phase 3.3 PG failover (Patroni plumbing).
	// Triggers a Patroni /switchover on the configured
	// PatroniURL (default http://localhost:8008). The
	// candidate field names the target PG node to
	// promote; the leader field is optional (Patroni
	// picks the current leader from its own state if
	// empty). After Patroni completes the switchover,
	// the watchdog (B210) detects the new DSN from
	// etcd and hot-reloads the pgxpool — skygate keeps
	// running on the new primary without restart.
	mux.Handle("POST /admin/database/failover", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseFailover)))
	// v1.5.0+ / B220 — Phase 3.7 PG failover rollback
	// (operator-driven). Re-uses the B219 Patroni
	// /switchover plumbing but with the OLD primary
	// as the candidate (read from db.last_failover
	// global_setting, written by the B219 handler
	// after a successful failover). The fully
	// automatic "system detects the new primary is
	// unhealthy + triggers the rollback without
	// operator intervention" flow is deferred to a
	// follow-up B-block (it needs a stable
	// "is_healthy_for_N_seconds" check + a
	// "no flap" guard that this B220 doesn't ship).
	mux.Handle("POST /admin/database/failover/rollback", authMW(http.HandlerFunc(adminSvc.PostAdminDatabaseFailoverRollback)))
	mux.Handle("GET /admin/database/migrate", authMW(http.HandlerFunc(adminSvc.GetAdminDatabaseMigrate)))
	mux.Handle("POST /admin/database/migrate", authMW(http.HandlerFunc(migrateSvc.PostAdminDatabaseMigrate)))
	mux.Handle("GET /admin/database/migrate/{id}/stream", authMW(http.HandlerFunc(migrateSvc.GetAdminDatabaseMigrateStream)))
	mux.Handle("GET /admin/database/migrate/{id}", authMW(http.HandlerFunc(adminSvc.GetAdminDatabaseMigrateRun)))
	// B214 (Phase 1.4.4 / 1.4.5): cancel + rollback
	// endpoints for the in-flight / completed run
	// workflow. The cancel button is visible only when
	// the run is in-flight (per framework's IsRunLive
	// check); the rollback button is visible only when
	// the run is in a terminal non-rolled-back state
	// (success / failed / cancelled).
	mux.Handle("POST /admin/database/migrate/{id}/cancel", authMW(http.HandlerFunc(migrateSvc.PostAdminDatabaseMigrateCancel)))
	mux.Handle("POST /admin/database/migrate/{id}/rollback", authMW(http.HandlerFunc(migrateSvc.PostAdminDatabaseMigrateRollback)))
}
