// Package admin — derp_relays.go
//
// v1.3.17: DERP relay CRUD handlers (per-row add/edit/delete/
// toggle/test) for the /admin/derp/relays page. The earlier
// /admin/derp/config (v0.11.0 Этап 14 v14) had a single
// textarea + bundled checkbox; the operator wanted the
// exit-nodes-style per-row management so they could track
// region metadata, sort order, and enable / disable without
// editing a comma-separated string.
//
// Routes (registered in cmd/skygate/main.go):
//   GET  /admin/derp/relays         — list + per-row actions
//   POST /admin/derp/relays/add     — add new relay
//   POST /admin/derp/relays/edit    — edit existing relay
//   POST /admin/derp/relays/delete  — delete (rejects bundled)
//   POST /admin/derp/relays/toggle  — flip enabled flag
//   POST /admin/derp/relays/test    — per-row "Test connection"
//
// The /admin/derp/config page is still served for the
// deprecated bundled-only form (it's the v0.11.0 surface
// and v1.3.17 keeps it working — the bundled row in
// derp_relays is the single source of truth, and
// integrations.go's save handler now writes both the
// legacy global_settings keys AND the derp_relays table).
//
// 2026-08-13: v1.3.17.

package admin

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"skygate/internal/db"
	"skygate/internal/derpcfg"
	"skygate/internal/derphealth"
	"skygate/internal/i18n"
)

// ---------- GET /admin/derp/relays ----------

// GetAdminDerpRelays renders the per-row DERP relay list.
// Auto-runs the one-shot backward-compat migration
// (db.AutoMigrateDerpRelays) on every page load — idempotent,
// gated by a "derp.relays_migrated"=1 global_settings marker.
//
// Renders admin/derp_relays.html with:
//
//	.Relays          []db.DerpRelay
//	.FlashSuccess    string (from ?ok=)
//	.FlashError      string (from ?err=)
//	.LastTestResult  *db.DerpRelay (id+latency_ms of the
//	                 most recent /test POST, so the operator
//	                 sees the test result inline)
func (s *Service) GetAdminDerpRelays(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := db.AutoMigrateDerpRelays(s.dbc()); err != nil {
		http.Error(w, "auto-migrate derp_relays: "+err.Error(),
			http.StatusInternalServerError)
		return
	}
	relays, err := db.ListDerpRelays(s.dbc())
	if err != nil {
		http.Error(w, "list derp_relays: "+err.Error(),
			http.StatusInternalServerError)
		return
	}
	// B540: the codes are turned into sentences HERE, with the request's language — the page used
	// to print the raw code ("added", "test_3=245ms") as if it were a message.
	lang := s.I18n.LangFromRequest(r)
	s.Backend.RenderWithLayout(w, r, "admin/derp_relays.html", c, map[string]any{
		"Relays":       DerpRelayRows(relays),
		"MapStatus":    s.derpRelayMapStatuses(),
		"FlashSuccess": relayFlashText(lang, r.URL.Query().Get("ok")),
		"FlashError":   relayErrText(lang, r.URL.Query().Get("err")),
		// B296 — the probe-host card: current effective value + which layer it
		// came from (db / env / default), plus the save/refuse flash.
		"ProbeHost":      derpcfg.Resolve(s.dbc()),
		"ProbeHostEnv":   derpcfg.EnvHost(),
		"ProbeHostSaved": r.URL.Query().Get("pok") == "1",
		"ProbeHostErr":   r.URL.Query().Get("perr"),
	})
}

// DerpRelayRow is one stored row AS THE RELAYS PAGE RENDERS IT: the row itself plus the single
// decision the template needs. Embedding keeps every existing field reachable (`.ID`,
// `.IsBundled`, …), so the table markup did not have to change.
//
// B448 (2026-10-30) — WHY THIS TYPE EXISTS AT ALL. The delete rule moved to the page as a bare
// `.Deletable` read, but the actions cell lives in `{{range .Relays}}`, which iterated
// `[]db.DerpRelay` — a struct with no such field. The result was not a missing button but a DEAD
// PAGE, on a release:
//
//	render: template: layout.html:364:2: executing "layout" at : error calling renderBody:
//	template: derp_relays.html:187:17: executing "body-admin-derp_relays" at <.Deletable>:
//	can't evaluate field Deletable in type db.DerpRelay
//
// The flag belongs where the template reads it, and the render test
// (internal/handlers/derp_relays_render_b448_test.go) executes the REAL template so a field the
// page reads but the handler does not pass can never ship again.
type DerpRelayRow struct {
	db.DerpRelay
	Deletable bool
}

// DerpRelayRows annotates the stored rows with the delete decision. Exported because the render
//
// The rule is the one db.DeleteDerpRelay enforces: a non-bundled row is always deletable, and a
// bundled row is deletable while ANOTHER bundled row remains — the LAST bundled row is the on/off
// switch for the bundled derper container, so it is not. Computed from the same slice the page
// prints, so the button and the handler cannot disagree.
func DerpRelayRows(relays []db.DerpRelay) []DerpRelayRow {
	bundled := 0
	for _, r := range relays {
		if r.IsBundled {
			bundled++
		}
	}
	out := make([]DerpRelayRow, 0, len(relays))
	for _, r := range relays {
		out = append(out, DerpRelayRow{DerpRelay: r, Deletable: !r.IsBundled || bundled > 1})
	}
	return out
}

// RelayMapStatus is one relay row's outcome in the map headscale fetches
// (B289) — the operator-visible half of the fix.
type RelayMapStatus struct {
	RegionID  int
	Host      string
	URL       string
	Bundled   bool
	Enabled   bool
	Published bool
	Via       string // address that answered the reachability probe
	Reason    string // why it is NOT published
	// B401 — WHAT this row is. The page must be able to say "this is a map document,
	// not a relay" and "this is the same host on another port", because the operator's
	// own list held one of each and nothing on the page explained either.
	Kind      derphealth.RelayKind
	KindNote  string // human-readable reason for a non-node row
	AltPort   bool   // same host as another row, different port
	AltPortOf int    // the other row's port
	// B447 (2026-10-30) — THE TWO ROWS OF ONE MACHINE MUST BE TELLABLE APART.
	//
	// Operator report: «два релея почему то одинаковых висят но один рабочий второй с ошибкой по
	// таблице ниже не понять какой из них с ошибкой». The table named BOTH rows by HOSTNAME only
	// (`derp.skynas.ru`), so the :443 relay and the :8443 LAN entry point were two identical
	// lines; the verdict lived in a separate column and only for the failed one.
	//
	// Endpoint is the row's host:PORT — the identity the operator asked for.
	Endpoint string
	// Probe is the row's own verdict in one sentence, for BOTH outcomes ("OK (524 ms, …)" and the
	// failure), so the working row and the broken one read differently on the same line.
	Probe string
	// B540 (2026-11-29) — PINNING A CLIENT TO THIS RELAY, ON THIS PAGE.
	//
	// Operator: «для закрепления необходимо переходить на другую страницу что не удобно». To pin a
	// device to a relay you had to open /admin/derp and read a FIXED block that said
	// `force-prefer-derp 900` — a literal region id, which is wrong on every install whose region
	// is not 900, and useless when several relays are configured (which one is 900?). The command
	// belongs on the row, built from THAT row's region, and only for a row the map actually
	// publishes: pinning a client to a relay headscale does not serve is a dead end.
	PinCommand string
}

var (
	mapStatusMu      sync.Mutex
	mapStatusCached  []RelayMapStatus
	mapStatusAt      time.Time
	mapStatusTTL     = 30 * time.Second
	mapStatusTimeout = 1500 * time.Millisecond
)

// derpRelayMapStatuses reports, per enabled row, whether
// `/admin/derp/relays/derpmap.json` will publish it and — when it will not — the
// reason and the addresses that were probed.
//
// WHY (live `skygate-host`, 2026-09-22): the operator's own derper was healthy
// and the map endpoint answered `{"Regions":[]}`, so no client ever used the
// local relay — and the ONLY place that said why was the journal, at debug-ish
// log level, three lines per headscale fetch. "Локальный DERP не работает" must
// be readable on the page that configures it. The list is probed with the SAME
// candidate/fallback logic the map endpoint uses, behind a 30s cache so opening
// the page cannot cost one dial timeout per dead row.
func (s *Service) derpRelayMapStatuses() []RelayMapStatus {
	mapStatusMu.Lock()
	if time.Since(mapStatusAt) < mapStatusTTL && mapStatusCached != nil {
		out := mapStatusCached
		mapStatusMu.Unlock()
		return out
	}
	mapStatusMu.Unlock()

	rows, err := s.dbc().Query(`SELECT region_id, hostname, COALESCE(url,''), COALESCE(is_bundled,0), COALESCE(enabled,0)
	                              FROM derp_relays ORDER BY is_bundled DESC, sort_order ASC, region_id ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	probeHost := derpcfg.DialHost(s.dbc())
	var out []RelayMapStatus
	for rows.Next() {
		var st RelayMapStatus
		var bundled, enabled int
		if err := rows.Scan(&st.RegionID, &st.Host, &st.URL, &bundled, &enabled); err != nil {
			continue
		}
		st.Bundled, st.Enabled = bundled == 1, enabled == 1
		// B401: name the row's kind first, so a map document or an alternative port is
		// explained even when it is disabled (the old reason only existed for enabled
		// rows, which is why two dead entries could sit in the list unlabelled).
		st.Kind, st.KindNote = derphealth.ClassifyRelayURL(st.URL)
		// B447: the row's identity is host:PORT. Two rows of one machine used to render as two
		// identical lines (`derp.skynas.ru`, `derp.skynas.ru`), and the verdict lived in a
		// separate column, so «какой из них с ошибкой» had no answer on the page.
		if st.URL != "" {
			st.Endpoint = fmt.Sprintf("%s:%d", derphealth.RelayHost(st.URL), derphealth.RelayPort(st.URL))
		}
		switch {
		case !st.Enabled:
			st.Reason = "row is disabled"
		case st.Kind == derphealth.RelayKindDerpMap:
			st.Reason = "url is a derpmap document, not a relay node (headscale merges the public map itself)"
		case st.Kind == derphealth.RelayKindOtherPath:
			st.Reason = st.KindNote
		default:
			port := publicDERPPortFromURL(st.URL)
			candidates := derpReachabilityCandidates(s.dbc(), st.Host, probeHost)
			// B289.1: dial the candidate ADDRESS, present the relay's public
			// hostname as SNI (derper's manual certmode resolves the cert by SNI).
			reach, via := probeDERPNodeReachableAny(derpProbeTargetsFor(candidates, st.Host), port, mapStatusTimeout)
			if reach.Reachable {
				st.Published = true
				st.Via = via
				st.Probe = fmt.Sprintf("OK — the probe answered via %s", via)
			} else {
				st.Reason = fmt.Sprintf("unreachable (probed %s): %s", strings.Join(candidates, ", "), reach.Err)
				st.Probe = fmt.Sprintf("FAIL — %s", reach.Err)
			}
		}
		// B447: a row that was not dialled still says WHY, on the same line as the ones that were.
		if st.Probe == "" {
			switch {
			case !st.Enabled:
				st.Probe = "not probed — the row is disabled"
			case st.Kind != derphealth.RelayKindNode:
				st.Probe = "not probed — " + st.KindNote
			default:
				st.Probe = "not probed"
			}
		}
		st.PinCommand = relayPinCommand(st)
		out = append(out, st)
	}
	// Second pass: the `:8443` shape needs EVERY row to answer "do I duplicate a host?".
	// The badge is rendered separately from Reason, so a row can be BOTH "unreachable"
	// and "the alternative port of a host that has a 443 entry" — which is exactly the
	// live case (the LAN port is unreachable from the container and that is fine).
	for i := range out {
		others := make([]string, 0, len(out)-1)
		for j, o := range out {
			if j != i {
				others = append(others, o.URL)
			}
		}
		if alt := derphealth.ClassifyAltPort(out[i].URL, others); alt.IsAltPort {
			out[i].AltPort = true
			out[i].AltPortOf = alt.OtherPort
		}
	}
	mapStatusMu.Lock()
	mapStatusCached, mapStatusAt = out, time.Now()
	mapStatusMu.Unlock()
	return out
}

// relayPinCommand is the client-side command that makes ONE device prefer THIS relay, or "" when
// the row cannot be pinned to. Pure, so the rule is testable without a database.
//
// B540: three conditions, and each one is a way the old fixed block lied —
//   - the row must be a RELAY NODE (a derpmap document or an unrelated path has no region a
//     client could prefer);
//   - the row must be PUBLISHED, because headscale serves a region no client can fetch from
//     nowhere — pinning to it would just be a slower path to the next relay;
//   - the region must be known (> 0), because the command's argument IS the region id.
//
// The literal `900` on /admin/derp was the old answer to "which region?": correct on exactly one
// install and misleading on every other.
func relayPinCommand(st RelayMapStatus) string {
	if !st.Published || st.Kind != derphealth.RelayKindNode || st.RegionID <= 0 {
		return ""
	}
	return fmt.Sprintf("sudo tailscale debug force-prefer-derp %d", st.RegionID)
}

// relayFlashText turns the ?ok= / ?err= CODES into sentences for the page.
//
// B540: the page printed the code itself. A Russian panel answered "added", "toggled" and
// "test_3=245ms" — identifiers, not messages, and the operator who asked for the page could not
// tell a success from an echo. The error codes were already translated (`derp.relays_err_*`); the
// success half never got keys. An UNKNOWN code is passed through unchanged on purpose: swallowing
// it would turn a future message into silence.
func relayFlashText(lang, raw string) string {
	if raw == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(raw, "test_all_"); ok {
		// test_all_<answered>_<probed>
		parts := strings.SplitN(rest, "_", 2)
		if len(parts) == 2 {
			return i18n.Tf(lang, "derp.relays_ok_test_all", parts[0], parts[1])
		}
		return raw
	}
	if rest, ok := strings.CutPrefix(raw, "test_"); ok {
		// test_<row id>=<latency>ms
		if id, ms, found := strings.Cut(rest, "="); found {
			return i18n.Tf(lang, "derp.relays_ok_tested", id, strings.TrimSuffix(ms, "ms"))
		}
		return raw
	}
	switch raw {
	case "added", "updated", "deleted", "toggled":
		return i18n.T(lang, "derp.relays_ok_"+raw)
	}
	return raw
}

// relayErrText is the error half of relayFlashText: `derp.relays_err_<code>` when a key exists,
// the code itself otherwise. The page used to do this lookup in the TEMPLATE (`t (printf
// "derp.relays_err_%s" …)`), which is why the success half could only ever be raw — one mechanism
// per page, and the handler now owns both.
func relayErrText(lang, code string) string {
	if code == "" {
		return ""
	}
	key := "derp.relays_err_" + code
	if msg := i18n.T(lang, key); msg != key {
		return msg
	}
	return code
}

// ---------- POST /admin/derp/relays/add ----------

// PostAdminDerpRelaysAdd handles the "Add new DERP relay"
// form. Admin-only. Redirects back to /admin/derp/relays
// with a flash message on success / error.
func (s *Service) PostAdminDerpRelaysAdd(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form",
			http.StatusFound)
		return
	}
	row := db.DerpRelay{
		Hostname:   strings.TrimSpace(r.FormValue("hostname")),
		URL:        strings.TrimSpace(r.FormValue("url")),
		RegionID:   db.MustParseInt(r.FormValue("region_id")),
		RegionCode: strings.TrimSpace(r.FormValue("region_code")),
		RegionName: strings.TrimSpace(r.FormValue("region_name")),
		SortOrder:  db.MustParseInt(r.FormValue("sort_order")),
		Notes:      strings.TrimSpace(r.FormValue("notes")),
		Enabled:    r.FormValue("enabled") == "1",
	}
	if row.URL == "" {
		http.Redirect(w, r, "/admin/derp/relays?err=url_required",
			http.StatusFound)
		return
	}
	// B401: a DERP MAP DOCUMENT is not a relay. AutoMigrateDerpRelays copied one in
	// from the legacy `derp.external_urls` (B265) and it then sat in the list looking
	// like a broken node — the operator's «висят ещё два не рабочих derp» included it.
	// Refusing it here is what keeps the row from coming back by hand.
	if kind, why := derphealth.ClassifyRelayURL(row.URL); kind != derphealth.RelayKindNode {
		http.Redirect(w, r, "/admin/derp/relays?err="+urlMsg(fmt.Errorf("%s", why)),
			http.StatusFound)
		return
	}
	if _, err := db.AddDerpRelay(s.dbc(), row); err != nil {
		msg := urlMsg(err)
		http.Redirect(w, r, "/admin/derp/relays?err="+msg,
			http.StatusFound)
		return
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.add",
		fmt.Sprintf("hostname=%s url=%s region_id=%d",
			row.Hostname, row.URL, row.RegionID))
	http.Redirect(w, r, "/admin/derp/relays?ok=added", http.StatusFound)
}

// ---------- POST /admin/derp/relays/edit ----------

// PostAdminDerpRelaysEdit handles the inline "Edit" form
// for an existing row. The form is rendered per-row in
// derp_relays.html (one <form> per row, with hidden id);
// the operator clicks "Save" to submit.
func (s *Service) PostAdminDerpRelaysEdit(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form",
			http.StatusFound)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=bad_id",
			http.StatusFound)
		return
	}
	row := db.DerpRelay{
		ID:         id,
		Hostname:   strings.TrimSpace(r.FormValue("hostname")),
		URL:        strings.TrimSpace(r.FormValue("url")),
		RegionID:   db.MustParseInt(r.FormValue("region_id")),
		RegionCode: strings.TrimSpace(r.FormValue("region_code")),
		RegionName: strings.TrimSpace(r.FormValue("region_name")),
		SortOrder:  db.MustParseInt(r.FormValue("sort_order")),
		Notes:      strings.TrimSpace(r.FormValue("notes")),
		Enabled:    r.FormValue("enabled") == "1",
	}
	if row.URL == "" {
		http.Redirect(w, r, "/admin/derp/relays?err=url_required",
			http.StatusFound)
		return
	}
	// B401: same refusal on EDIT — correcting a row must not be a way to store a map
	// document as a relay node. A legacy row that is already such a document can still
	// be deleted or disabled; only saving it AS a relay is refused.
	if kind, why := derphealth.ClassifyRelayURL(row.URL); kind != derphealth.RelayKindNode {
		http.Redirect(w, r, "/admin/derp/relays?err="+urlMsg(fmt.Errorf("%s", why)),
			http.StatusFound)
		return
	}
	if err := db.UpdateDerpRelay(s.dbc(), row); err != nil {
		msg := urlMsg(err)
		http.Redirect(w, r, "/admin/derp/relays?err="+msg,
			http.StatusFound)
		return
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.edit",
		fmt.Sprintf("id=%d hostname=%s url=%s",
			row.ID, row.Hostname, row.URL))
	http.Redirect(w, r, "/admin/derp/relays?ok=updated", http.StatusFound)
}

// ---------- POST /admin/derp/relays/delete ----------

// PostAdminDerpRelaysDelete removes a row. The bundled
// row is undeletable (db.DeleteDerpRelay returns
// ErrDerpRelayBundledUndeletable) — the operator should
// toggle its enabled flag instead, which is the on/off
// switch for the bundled derper container.
func (s *Service) PostAdminDerpRelaysDelete(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form",
			http.StatusFound)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=bad_id",
			http.StatusFound)
		return
	}
	if err := db.DeleteDerpRelay(s.dbc(), id); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err="+urlMsg(err),
			http.StatusFound)
		return
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.delete",
		fmt.Sprintf("id=%d", id))
	http.Redirect(w, r, "/admin/derp/relays?ok=deleted", http.StatusFound)
}

// ---------- POST /admin/derp/relays/toggle ----------

// PostAdminDerpRelaysToggle flips the enabled flag for
// one row. Used both for the per-row "Disable / Enable"
// button on external relays AND as the on/off switch for
// the bundled derper container.
func (s *Service) PostAdminDerpRelaysToggle(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form",
			http.StatusFound)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=bad_id",
			http.StatusFound)
		return
	}
	row, err := db.ToggleDerpRelayEnabled(s.dbc(), id)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err="+urlMsg(err),
			http.StatusFound)
		return
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.toggle",
		fmt.Sprintf("id=%d enabled=%t", row.ID, row.Enabled))
	http.Redirect(w, r, "/admin/derp/relays?ok=toggled", http.StatusFound)
}

// ---------- POST /admin/derp/relays/test ----------

// PostAdminDerpRelaysTest runs the same 5s probe as the
// /admin/derp/config "Test all" button, but for ONE row.
// Result is rendered as a flash via ?ok= or ?err= — the
// page reads ?ok= and shows a per-row "X ms ✓" badge.
func (s *Service) PostAdminDerpRelaysTest(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form",
			http.StatusFound)
		return
	}
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=bad_id",
			http.StatusFound)
		return
	}
	row, err := db.GetDerpRelay(s.dbc(), id)
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err="+urlMsg(err),
			http.StatusFound)
		return
	}
	if row.URL == "" {
		// Bundled row — the URL is generated at apply
		// time. The operator can run Apply to refresh,
		// but we can also report the local probe target
		// (the derper's debug endpoint).
		http.Redirect(w, r,
			"/admin/derp/relays?err=bundled_has_no_url",
			http.StatusFound)
		return
	}
	result := probeDerpURL(row.URL)
	msg := fmt.Sprintf("test_%d=%dms", row.ID, result.LatencyMS)
	if !result.OK {
		http.Redirect(w, r,
			"/admin/derp/relays?err="+urlMsgFromString(result.Err),
			http.StatusFound)
		return
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.test",
		fmt.Sprintf("id=%d url=%s ok=true latency_ms=%d",
			row.ID, row.URL, result.LatencyMS))
	http.Redirect(w, r, "/admin/derp/relays?ok="+msg,
		http.StatusFound)
}

// ---------- POST /admin/derp/relays/test-all (B540) ----------

// PostAdminDerpRelaysTestAll probes EVERY configured relay and reports one verdict.
//
// WHY (B540): the per-row Test button arrived with the table, but the LEGACY form
// (/admin/derp/config) still had «Проверить все» — the only control there that asked a question
// about all relays at once. So an install with three relays kept a reason to visit the deprecated
// page, and the answer it gave was about `derp.external_urls` (the pre-1.3.17 seed list), not
// about the rows headscale is actually told about. This probes the ROWS.
//
// Parallel on purpose: probeDerpURL dials with its own timeout, so a sequential run over a list
// with dead entries would hold the POST for N × timeout — a form submit that looks hung.
func (s *Service) PostAdminDerpRelaysTestAll(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=parse_form", http.StatusFound)
		return
	}
	rows, err := db.ListDerpRelays(s.dbc())
	if err != nil {
		http.Redirect(w, r, "/admin/derp/relays?err=internal", http.StatusFound)
		return
	}

	type relayProbe struct {
		url string
	}
	var targets []relayProbe
	for _, row := range rows {
		if !row.Enabled || row.URL == "" {
			continue
		}
		// A derpmap document or an unrelated path is not a relay: the legacy "Test all" probed
		// whatever was in the CSV, which is how a 404 path could be reported as a failed relay.
		if kind, _ := derphealth.ClassifyRelayURL(row.URL); kind != derphealth.RelayKindNode {
			continue
		}
		targets = append(targets, relayProbe{url: row.URL})
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	answered, failed := 0, 0
	for _, tgt := range targets {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			res := probeDerpURL(u)
			mu.Lock()
			if res.OK {
				answered++
			} else {
				failed++
			}
			mu.Unlock()
		}(tgt.url)
	}
	wg.Wait()

	s.Backend.Audit(c.UserID, c.Username, "derp_relay.test_all",
		fmt.Sprintf("probed=%d answered=%d failed=%d", len(targets), answered, failed))
	// The flash carries COUNTS, not a sentence: the page resolves them in the request's language.
	http.Redirect(w, r,
		fmt.Sprintf("/admin/derp/relays?ok=test_all_%d_%d", answered, len(targets)),
		http.StatusFound)
}

// ---------- helpers ----------

// ---------- POST /admin/derp/relays/probe-host (B296) ----------

// PostAdminDerpRelaysProbeHost saves (or clears) the operator's "where can this
// container reach the relay" hint.
//
// WHY A DB ROW AND NOT JUST .env — the live host, 2026-09-23. B289.1 added
// SKYGATE_DERP_PROBE_HOST and deploy.sh writes it into .env, but the skygate
// container is created from `env_file: .env`, and Docker freezes that
// environment at container CREATION: `docker compose restart` keeps the old
// value, so applying an edit meant `--force-recreate` (AGENTS trap #3) from an
// SSH session — for a value the operator can see is missing on this very page
// («пропущен: unreachable …»). The hint is now resolved per probe from
// internal/derpcfg (DB override > .env > none), so saving here takes effect on
// the NEXT probe: the map verdict, the STUN tile and the derp_health cron all
// re-read it. Nothing is recreated and docker-compose.yml is never touched.
func (s *Service) PostAdminDerpRelaysProbeHost(w http.ResponseWriter, r *http.Request) {
	c := s.Backend.CurrentUser(r)
	if c == nil || !c.IsAdmin {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin/derp/relays?perr=parse_form", http.StatusFound)
		return
	}
	clear := r.FormValue("action") == "clear"
	raw := ""
	if !clear {
		raw = r.FormValue("probe_host")
	}
	if err := derpcfg.Save(s.dbc(), raw); err != nil {
		code := "invalid"
		var ve *derpcfg.ValidationError
		if errors.As(err, &ve) {
			code = ve.Code
		}
		log.Printf("derp_relay.probe_host: refusing %q (admin=%s): %v", raw, c.Username, err)
		s.Backend.Audit(c.UserID, c.Username, "derp_relay.probe_host",
			fmt.Sprintf("err=%s value=%q", code, raw))
		http.Redirect(w, r, "/admin/derp/relays?perr="+code, http.StatusFound)
		return
	}
	// The verdicts on this page are cached for 30s; drop the cache so the
	// redirect renders the map result for the value just saved.
	mapStatusInvalidate()
	res := derpcfg.Resolve(s.dbc())
	action := "save"
	if clear {
		action = "clear"
	}
	s.Backend.Audit(c.UserID, c.Username, "derp_relay.probe_host",
		fmt.Sprintf("action=%s value=%q effective=%q source=%s",
			action, raw, res.Host, res.Source))
	http.Redirect(w, r, "/admin/derp/relays?pok=1", http.StatusFound)
}

// mapStatusInvalidate drops the cached per-row map verdicts (B289's 30s cache)
// so a change that affects the probe target is visible on the very next render.
func mapStatusInvalidate() {
	mapStatusMu.Lock()
	mapStatusCached = nil
	mapStatusAt = time.Time{}
	mapStatusMu.Unlock()
}

// urlMsg returns a short, URL-safe error code for the
// ?err= flash parameter. The template looks up the
// localized message via catalog_derp.go. Long messages
// are truncated to keep the redirect URL short.
func urlMsg(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "duplicate"):
		return "duplicate_url"
	case strings.Contains(s, "bundled") && strings.Contains(s, "exists"):
		return "bundled_exists"
	case strings.Contains(s, "bundled") && strings.Contains(s, "deletable"):
		return "bundled_undeletable"
	case strings.Contains(s, "not found"):
		return "not_found"
	case strings.Contains(s, "url is required"):
		return "url_required"
	case strings.Contains(s, "parse"):
		return "bad_id"
	}
	return "internal"
}

// urlMsgFromString is the same as urlMsg but for the
// probeDerpURL error path (which returns a string, not
// an error). Just URL-encodes the first 80 chars.
func urlMsgFromString(s string) string {
	if len(s) > 80 {
		s = s[:80]
	}
	return "probe_" + strings.ReplaceAll(s, " ", "_")
}
