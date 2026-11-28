// routes_admin_backup.go — B528 step 9 (2026-11-27): the /admin/backup family.
//
// registerRoutes() is a BUDGETED function (B525) and a 1 000-line route table is read by
// nobody: the audit's complaint was that a reader cannot find the endpoint they care
// about. This family moves here VERBATIM — 11 registrations: the backup page, the four
// legacy actions that predate the destination/schedule form (save, restore, download and
// the S3 stream), the destination + schedule config pair, the connection test, the manual
// run, and the two B142 controls (verify-now, toggle).
//
// Two comments travel with their routes because a route string alone does not say WHY a
// control exists: the S3 stream closes the gap where the operator had to `aws s3 cp` the
// archive down and re-upload it to the restore form, and "Verify now" was added because
// verification previously meant hand-running scripts/verify_backup.sh on the VM.
//
// The parameter list is the usual three, derived by the compiler: (mux, authMW, adminSvc).
package main

import (
	"net/http"

	adminsvc "skygate/internal/feature/admin"
)

// registerAdminBackupRoutes registers the /admin/backup family: the page and the ten
// actions behind it.
func registerAdminBackupRoutes(mux *http.ServeMux, authMW func(http.Handler) http.Handler, adminSvc *adminsvc.Service) {

	mux.Handle("GET /admin/backup", authMW(http.HandlerFunc(adminSvc.GetAdminBackup)))
	mux.Handle("POST /admin/backup/save", authMW(http.HandlerFunc(adminSvc.PostAdminBackupSave)))
	mux.Handle("POST /admin/backup/restore", authMW(http.HandlerFunc(adminSvc.PostAdminBackupRestore)))
	mux.Handle("GET /admin/backup/download", authMW(http.HandlerFunc(adminSvc.GetAdminBackupDownload)))
	// 2026-08-12 v1.3.8 (BL-18): stream an S3 backup
	// directly to the operator's browser. Triggered
	// by the "Download from S3" button on
	// /admin/backup when LastArchive starts with
	// "s3://". Closes the gap where the operator
	// had to `aws s3 cp` (or `mc cp`) the file
	// down and then re-upload to
	// /admin/backup/restore.
	mux.Handle("GET /admin/backup/download-s3", authMW(http.HandlerFunc(adminSvc.GetAdminBackupDownloadS3)))
	// 2026-07-14: Этап 14 v6 — destination & schedule config.
	// /admin/backup itself serves the form; the four action
	// endpoints accept POSTs from the form buttons. No CSRF
	// (admin-only; the legacy /admin/backup/save also has
	// none).
	mux.Handle("GET /admin/backup/config", authMW(http.HandlerFunc(adminSvc.GetAdminBackupConfig)))
	mux.Handle("POST /admin/backup/config", authMW(http.HandlerFunc(adminSvc.PostAdminBackupConfig)))
	mux.Handle("POST /admin/backup/test", authMW(http.HandlerFunc(adminSvc.PostAdminBackupTest)))
	mux.Handle("POST /admin/backup/run", authMW(http.HandlerFunc(adminSvc.PostAdminBackupRun)))
	// 2026-08-18 (B142, v1.4.1): "Verify now" button on
	// /admin/backup. The pre-B142 page only had "Run now"
	// for backup creation; verify had to be triggered
	// by hand-running scripts/verify_backup.sh on the
	// VM. B142 adds the manual button so the operator
	// can verify a freshly-created backup without
	// waiting for the weekly schedule.
	mux.Handle("POST /admin/backup/verify-now", authMW(http.HandlerFunc(adminSvc.PostAdminBackupVerifyNow)))
	mux.Handle("POST /admin/backup/toggle", authMW(http.HandlerFunc(adminSvc.PostAdminBackupToggle)))
}
