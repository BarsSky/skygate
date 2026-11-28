// routes_admin_devices.go — B528 step 10 (2026-11-29): the /admin/devices family.
//
// registerRoutes() is a BUDGETED function (B525) and a 1 000-line route table is read by
// nobody: a reader cannot find the endpoint they care about. This family moves here
// VERBATIM — 11 registrations: the devices page, the node tag pair (`/admin/nodes/{id}/tag`
// and `/untag`), the seven admin writes (meta override, sync-from-headscale, claim-all-for-
// user, force-backfill-tags, transfer, adopt, delete) and the admin preferred-exit override.
//
// The family is a SET of routes, not a neighbourhood: the page and its writes sat in one run
// of routes.go, while the preferred-exit override lived next to the /my self-service page it
// overrides — because the HANDLER lives in feature/my. That is why this registry needs a
// FOURTH parameter, and the compiler derived it, not a preference: (mux, authMW, adminSvc,
// mySvc).
//
// The comments travel with their routes. They are not decoration: "sync-from-headscale"
// explains that the /exit_nodes bot reads node_owner_map and sees nothing until the button is
// pressed; "adopt" is a different operation from "transfer" (INSERT with no prior dev-tag
// versus UPDATE of an existing row); and the delete is the admin-scoped escape hatch for
// orphan / duplicate / stuck devices, not the per-user delete on /my/devices.
package main

import (
	"net/http"

	adminsvc "skygate/internal/feature/admin"
	mysvc "skygate/internal/feature/my"
)

// registerAdminDevicesRoutes registers the /admin/devices family: the page, the tag pair,
// the seven admin writes and the admin preferred-exit override.
func registerAdminDevicesRoutes(mux *http.ServeMux, authMW func(http.Handler) http.Handler, adminSvc *adminsvc.Service, mySvc *mysvc.Service) {
	// 2026-07-25: v0.28.4 — admin override for a
	// specific DEVICE's preferred exit-node. The
	// admin can pin any device to any exit-node
	// (e.g. set workstation-3 → relay-3 for the operator).
	// The form posts user_id + device_hostname +
	// tag; the handler stores the pref in
	// device_exit_node_prefs.
	// The handler lives in feature/my, next to the self-service page it overrides — that is
	// why this registry needs mySvc as its fourth parameter. The stale pointer that used to
	// sit next to the page ("... — see below", written when the handler moved) was removed
	// by this move, which is the whole of the 279 -> 278 fall in the package total: no
	// registration was lost, the commented duplicate that C1 counts is simply gone.
	mux.Handle("POST /admin/devices/preferred-exit", authMW(http.HandlerFunc(mySvc.PostAdminDevicePreferredExit)))

	mux.Handle("GET /admin/devices", authMW(http.HandlerFunc(adminSvc.GetAdminDevices)))
	mux.Handle("POST /admin/nodes/{id}/tag", authMW(http.HandlerFunc(adminSvc.PostAdminNodeTag)))
	mux.Handle("POST /admin/nodes/{id}/untag", authMW(http.HandlerFunc(adminSvc.PostAdminNodeUntag)))
	// 2026-07-29: v0.31.x — per-device OS + device_type
	// manual override. The form (rendered in
	// admin/devices.html) POSTs {node_id, os, device_type}
	// here. "unknown" re-enables auto-detect on the next
	// /my/devices load.
	mux.Handle("POST /admin/devices/{id}/meta", authMW(http.HandlerFunc(adminSvc.PostAdminDeviceMeta)))
	// 2026-07-15: v0.14.0 — "Sync from headscale" button.
	// Re-populates node_owner_map from headscale's authoritative
	// view. The /exit_nodes bot command reads from node_owner_map;
	// if the operator tagged a relay directly in headscale (not
	// via skygate's PostAdminNodeTag), the bot reports "no nodes"
	// until this button is clicked. /sync_nodes bot command hits
	// the same DB helper.
	mux.Handle("POST /admin/devices/sync-from-headscale", authMW(http.HandlerFunc(adminSvc.PostAdminDevicesSyncFromHeadscale)))
	// B-mod-first-run-adoption T4-T5: bulk-claim handler. The
	// operator's escape hatch for "I imported headscale users
	// as portal users, now I need to attach their existing
	// nodes" — every node_owner_map row matching that headscale
	// user gets its tagged_by_user_id set to the portal user.
	// Closes the operator-side gap where nodes joined via
	// `headscale preauthkeys create` (not via /my/preauth)
	// don't get auto-attributed by nodeownership.Backfill
	// (Strategies A/C/D/E all need a preauth key or existing
	// tag to match).
	mux.Handle("POST /admin/devices/claim-all-for-user", authMW(http.HandlerFunc(adminSvc.PostAdminDevicesClaimAllForUser)))
	// 2026-08-09: v0.33.1.20 — "Force resync all tags" admin
	// action. Iterates every portal user and runs the
	// per-user backfill (the same helper /my/devices runs
	// on every page load), so the operator can apply the
	// per-device dev-tags to users who haven't loaded
	// /my/devices since their device joined the tailnet.
	// Also handles the rename detection (existing.hostname
	// != n.Hostname) that v0.33.1.20 added to
	// nodeownership.Backfill.
	mux.Handle("POST /admin/devices/force-backfill-tags", authMW(http.HandlerFunc(adminSvc.PostAdminDevicesForceBackfillTags)))
	// 2026-08-09: v0.33.1.20 — reassign a node to a
	// different portal user. Resolves orphan rows like the
	// v0.33.1.19 svyatoslava conflict by Upsert + UntagNode
	// (old dev-tag) + AddTag (new dev-tag). The ACL re-apply
	// is a separate manual step (the handler's redirect
	// message tells the operator).
	mux.Handle("POST /admin/devices/transfer", authMW(http.HandlerFunc(adminSvc.PostAdminDeviceTransfer)))
	// B257 (v1.5.8+, 2026-09-16): per-device adoption for the
	// "pre-existing headscale, skygate installed later" case.
	// Different from Transfer: the node has NO node_owner_map
	// row yet, so the handler INSERTs instead of UPDATEs and
	// doesn't try to UntagNode (no prior dev-tag to drop).
	// Backs the "Devices awaiting adoption" card on
	// /admin/devices (see internal/feature/admin/adopt_devices.go
	// for the scanner + handler).
	mux.Handle("POST /admin/devices/adopt", authMW(http.HandlerFunc(adminSvc.PostAdminDeviceAdopt)))
	// B169 (v1.5.2) — admin-side device deletion. B162
	// (v1.5.1) is the per-user delete on /my/devices;
	// this one is the admin-scoped delete on /admin/devices
	// for cleaning up orphan / duplicate / stuck devices.
	// Admin-only (handler does the c.IsAdmin check).
	mux.Handle("POST /admin/devices/{id}/delete", authMW(http.HandlerFunc(adminSvc.PostAdminDeviceDelete)))
}
