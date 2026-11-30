// headscale_version_track_b543.go — B543 (2026-11-30)
//
// «стоит этот механизм сделать отслеживаемым, потому что позволит ориентироваться если
// обновление пройдёт не от skygate».
//
// The panel already DETECTS the running headscale version (B297) and already STORES a
// declaration (B542). What it could not answer is the question that matters when somebody
// upgrades headscale by hand — from a shell, from the OS package manager, from another
// tool: «когда версия изменилась и с какой на какую?». Without that, a panel that shows
// `0.29.7` looks exactly like a panel that always showed `0.29.7`.
//
// So the DETECTED version is now a TRACKED FACT:
//
//	headscale.version_seen      — the last version the daemon answered
//	headscale.version_seen_at   — when it first answered that
//	headscale.version_prev      — the version it replaced (for the "from → to" line)
//
// A change is recorded with an AUDIT row (`headscale.version_changed`, `from=X to=Y`),
// a log line, and a rendered line on the page. It is deliberately NOT a Telegram alert:
// an out-of-band upgrade is something the operator DID, and a notification about one's own
// action trains people to ignore the channel.
package admin

import (
	"database/sql"
	"log"
	"time"

	"skygate/internal/db"
	"skygate/internal/headscale_version"
	"skygate/internal/localtime"
)

// Version change keys (DATA, never paths).
const (
	versionSeenKey   = "headscale.version_seen"
	versionSeenAtKey = "headscale.version_seen_at"
	versionPrevKey   = "headscale.version_prev"
)

// versionTrack is what the page renders about the last observed change.
type versionTrack struct {
	// Changed is true when the version answered THIS render differs from the stored one.
	Changed bool
	// From / To are the versions around the change ("" = first observation).
	From string
	To   string
	// At is when the observed version was first seen.
	At string
	// SameSince is the age of the current observation ("обновлено 3 дня назад").
	Since string
}

// trackVersion records a detected version and reports a change.
//
// A no-op when there is nothing to compare (undetected, identical) — and when the DB is
// unavailable, because a page render must never fail on bookkeeping.
func (s *Service) trackVersion(detected string) versionTrack {
	if detected == "" || s.dbc() == nil {
		return versionTrack{}
	}
	seen, _ := db.GetGlobalSetting(s.dbc(), versionSeenKey, "")
	seenAt, _ := db.GetGlobalSetting(s.dbc(), versionSeenAtKey, "")
	if seen == detected {
		return versionTrack{To: detected, At: seenAt, Since: versionAge(seenAt)}
	}
	// A different version — or the first one ever.
	prev := seen
	now := time.Now().UTC()
	if prev != "" {
		// The change is a FACT about the install, not about the panel: log it plainly.
		log.Printf("headscale-version: CHANGE OBSERVED — the daemon now answers %s (previously %s); this was not necessarily done through skygate",
			detected, prev)
		s.Backend.Audit(0, "system", "headscale.version_changed",
			"from="+prev+" to="+detected+" seen_at="+now.Format(time.RFC3339))
	}
	writeSetting(s.dbc(), versionSeenKey, detected)
	writeSetting(s.dbc(), versionSeenAtKey, now.Format(time.RFC3339))
	if prev != "" {
		writeSetting(s.dbc(), versionPrevKey, prev)
	}
	return versionTrack{
		Changed: prev != "",
		From:    prev,
		To:      detected,
		At:      now.Format(time.RFC3339),
	}
}

// writeSetting is a one-line, log-on-failure wrapper: bookkeeping never blocks a render.
func writeSetting(d *sql.DB, k, v string) {
	if err := db.SetGlobalSetting(d, k, v); err != nil {
		log.Printf("headscale-version: store %s: %v", k, err)
	}
}

// versionAge renders a coarse age for the "same version since" hint. Empty when the
// timestamp is missing or unparseable — the page then simply omits the hint.
func versionAge(stamp string) string {
	if stamp == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	return localtime.FormatDate(t)
}

// VersionChangeLine is the rendered sentence for the page, resolved by the caller with
// the request's language. Pure, so the page and a test agree on WHEN a line appears.
func VersionChangeLine(tr versionTrack, lang string, format func(string, string, string) string) string {
	if !tr.Changed || tr.From == "" {
		return ""
	}
	return format(lang, tr.From, tr.To)
}

// headscale_version keeps the import honest for the key constants above.
var _ = headscale_version.VersionPinSettingKey
