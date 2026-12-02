package handlers

// exit_nodes_render_test.go — regression test for the v0.33.1.29 B81
// SSH-target fallback chain on /admin/exit-nodes.
//
// Why a render test (not just a unit test on db.LookupExitServerSSHTarget)?
// The B81 fix touches three layers:
//   1. internal/db (LookupExitServerSSHTarget helper) — unit-tested in
//      internal/db/exit_servers_test.go (4 cases).
//   2. internal/feature/exit_rules/sync.go (the SSH call path) —
//      covered by inspection + a small wiring note (the integration
//      is too tightly coupled to *headscale.Client to mock without
//      a v0.34 refactor).
//   3. THIS file: the /admin/exit-nodes.html template must
//        a) render the B81 "auto (Tailscale IP)" badge when the
//           resolved SSH target came from the Tailscale IP fallback,
//        b) render the "Use Tailscale IP" button when the stored
//           ssh_target DIFFERS from the resolved one (so the
//           operator has a one-click migration path),
//        c) include the new form helper text under the ssh_target
//           input field (so a fresh add naturally leaves ssh_target
//           empty and picks up the auto-fallback),
//        d) NOT regress the v0.33.1 ssh_target column rendering
//           (the stored value still shows when no Tailscale IP is
//           set).
//
// The test funcmap mirrors the production funcmap (templates.go)
// so a future change to the template that uses a helper not in
// the funcmap fails the test, not the page load.

import (
	"bytes"
	"encoding/json"
	"html/template"
	"strings"
	"testing"
)

// stubIPv6Facts mirrors admin.ipv6Facts for the B545 blocks. The page always supplies
// the real value; this stub exists so a template edit that needs another field fails in
// the test with "can't evaluate field X" instead of on the live page (B539 lesson).
type stubIPv6Facts struct {
	NoCount         int
	UnapprovedCount int
	UnmeasuredCount int
	Evidence        []stubIPv6EvidenceRow
	UnapprovedHosts []string
	UnmeasuredHosts []string
	// B547: the path-MTU facts and how many are the black-hole combination.
	MTU          []stubMTURow
	MTURiskCount int
}

// stubMTURow mirrors admin.mtuEvidenceRow (host, detail line, risk flag).
type stubMTURow struct {
	Host   string
	Detail string
	Risk   bool
}

// stubIPv6EvidenceRow mirrors admin.ipv6EvidenceRow (the two fields the v6 banner prints).
type stubIPv6EvidenceRow struct {
	Host   string
	Detail string
}

// stubExitNodeInfo mimics the live admin.ExitNodeInfo for the
// fields the template reads in the SSH column. If a future
// template edit accesses a field not on this stub, the test
// panics with "can't evaluate field X in type handlers.stubExitNodeInfo"
// — same signal as the v0.33.1.2 B78 test pattern. The
// healthy/state/last-seen fields are added because the
// hostname column also renders them (the health dot/half/empty
// circle), and the test needs the row to render past that
// column to actually reach the SSH column we're asserting on.
type stubExitNodeInfo struct {
	NodeID            string
	Hostname          string
	TailscaleIP       string
	SSHTarget         string
	ResolvedSSHTarget string
	SSHTargetAuto     bool
	SSHKeyPath        string
	// B292: the effective key path the next sync will use, its verdict
	// (ok/unset/missing/…) and the reason + fix shown as the badge tooltip. The
	// SSH column renders a warning badge when the state is not "ok".
	EffectiveSSHKeyPath string
	SSHKeyState         string
	SSHKeyNote          string
	// B293: this relay IS this host — routes are applied locally, no SSH/key.
	LocalRelay     bool
	LocalTransport string
	Enabled        bool
	Healthy        bool
	State          string
	LastSeenAgo    string
	Routes         []string
	RouteCount     int
	AcceptRoutes   int
	// B515.1: what the relay ITSELF reported about accept-routes, and the page's tone
	// for it (danger / ok / warn). The template renders a second column from these two
	// fields, next to the desired tri-state above.
	ObserveAcceptRoutes     string
	ObserveAcceptRoutesTone string
	Tags                    []string
	AdvertisesV4Default     bool
	AdvertisesV6Default     bool
	ApprovedV6Default       bool
	ApprovedRoutesOK        bool
	SyncStatus              string
	Description             string
	// B312: the relay's location and where it came from (manual/auto). The template
	// now renders a location column plus the form that sets it, so this stub has to
	// carry the same three fields as admin.ExitNodeInfo — that is exactly the signal
	// this stub exists to give (see the comment above).
	Location       string
	LocationSource string
	LocationKnown  bool
}

// loadExitNodesBody parses the exit_nodes.html body template with
// a minimal funcmap that mirrors the production funcmap. The
// catalog lookups (t / tf) are stubbed to return the key as-is
// — the test cares about the TEMPLATE STRUCTURE (which i18n keys
// are referenced, where the new button shows up), not the
// translated strings (those are covered by the i18n parity test).
func loadExitNodesBody(t *testing.T) *template.Template {
	t.Helper()
	data, err := templatesFS.ReadFile("templates/admin/exit_nodes.html")
	if err != nil {
		t.Fatalf("read exit_nodes.html: %v", err)
	}
	tpl, err := template.New("test").Funcs(template.FuncMap{
		"t":        func(key string) string { return key },
		"tf":       func(key string, args ...any) string { return key },
		"safeJS":   func(s string) template.JS { return template.JS(s) },
		"safeHTML": func(s string) template.HTML { return template.HTML(s) },
		"th":       func(key string, args ...any) template.HTML { return template.HTML(key) },
		"safeJSON": func(s string) template.JS {
			b, _ := json.Marshal(s)
			return template.JS(b)
		},
	}).Parse(string(data))
	if err != nil {
		t.Fatalf("parse exit_nodes.html: %v", err)
	}
	return tpl
}

// stubStaleExitPref mimics admin.StaleExitPref for the B356 banner. The template
// reads exactly these fields; an edit that needs another one fails here as
// "can't evaluate field X in type handlers.stubStaleExitPref" instead of on the page.
//
// B361 (2026-10-07) widened this list with the fields the new one-click fix renders:
// `UserID` (the form's hidden target), `ViaEnabled` (posted back unchanged, so the
// control flips the RELAY and not the operator's via setting), `Rules` /
// `PrefRelayPrefixes` / `AlternativeRelay` / `AlternativePrefixes` (the facts the
// sentence names), and the two pre-rendered sentences the handler builds from the
// catalogue.
type stubStaleExitPref struct {
	UserID              int64
	Username            string
	DeviceHostname      string
	PrefTag             string
	RelayHostname       string
	RelayState          string
	RelayKnown          bool
	HumanPinned         bool
	SetByUserID         int64
	Reason              string
	Cause               string
	CandidateTag        string
	Rules               int
	PrefRelayPrefixes   int
	AlternativeRelay    string
	AlternativePrefixes int
	ViaEnabled          bool
	ServesLine          string
	RulesLine           string
}

// TestExitNodesRendersB356_StalePrefBanner — B356 (2026-10-07).
//
// The operator's report was that a device stayed pinned to an offline relay "and no
// page or log said so". This pins the page half: the banner must name the device, the
// stored preference, the relay's measured state, the reason and where the data plane
// points — and it must say that a HUMAN's pin will not be rewritten by the engine,
// because that is the row the reconciler deliberately leaves alone.
func TestExitNodesRendersB356_StalePrefBanner(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes":        []stubExitNodeInfo{},
		"TotalCount":   0,
		"HealthyCount": 0,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
		"StalePrefs": []stubStaleExitPref{
			{
				UserID: 1, Username: "skyadmin", DeviceHostname: "skyworker",
				PrefTag:       "tag:dev-infra-karolina",
				RelayHostname: "karolina", RelayState: "offline", RelayKnown: true,
				HumanPinned: false, Reason: "stale-pref-relay-unusable", Cause: "unusable",
				CandidateTag: "tag:dev-infra-emilia",
				ServesLine:   "stale_pref_serves_nothing RENDERED", RulesLine: "stale_pref_rules_line RENDERED",
			},
			{
				UserID: 6, Username: "michail", DeviceHostname: "basic",
				PrefTag:       "tag:dev-infra-karolina",
				RelayHostname: "karolina", RelayState: "offline", RelayKnown: true,
				HumanPinned: true, SetByUserID: 7, Reason: "stale-pref-human-pinned", Cause: "unusable",
				CandidateTag: "tag:dev-infra-emilia",
				ServesLine:   "stale_pref_serves_nothing RENDERED", RulesLine: "stale_pref_rules_line RENDERED",
			},
			{
				// B361: the a71 shape — a device with NO rules pinned to a relay that
				// owns nothing. It must render the same banner (visible), the no-rules
				// cause and the one-click fix.
				UserID: 1, Username: "skyadmin", DeviceHostname: "a71",
				PrefTag:       "tag:dev-infra-emilia",
				RelayHostname: "emilia", RelayState: "online", RelayKnown: true,
				HumanPinned: true, SetByUserID: 1, Reason: "stale-pref-no-rules", Cause: "no-rules",
				CandidateTag: "tag:dev-infra-karolina",
				ServesLine:   "stale_pref_serves_nothing RENDERED", RulesLine: "stale_pref_no_rules_line RENDERED",
			},
		},
		"StalePrefsCount": 3,
		"StalePrefsHuman": 2,
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"exit_nodes.prefix_owner.stale_pref_title",
		"exit_nodes.prefix_owner.stale_pref_cause_unusable",
		"exit_nodes.prefix_owner.stale_pref_cause_no_rules",
		"exit_nodes.prefix_owner.stale_pref_consequence",
		"exit_nodes.prefix_owner.stale_pref_human_badge",
		"exit_nodes.prefix_owner.stale_pref_derived_badge",
		"tag:dev-infra-karolina",
		"tag:dev-infra-emilia",
		"stale-pref-relay-unusable",
		"skyworker",
		// B361: the a71 row, its named reason and the two controls.
		"a71",
		"stale-pref-no-rules",
		"stale_pref_no_rules_line RENDERED",
		"stale_pref_serves_nothing RENDERED",
		"exit_nodes.prefix_owner.stale_pref_action_switch",
		"exit_nodes.prefix_owner.stale_pref_action_clear",
		"/admin/devices/preferred-exit",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the stale-preference banner must render %q, got:\n%s", want, got)
		}
	}
	// The one-click switch must POST the candidate relay for the device it belongs to —
	// a control that posts the wrong hostname would re-point somebody else's device.
	if !strings.Contains(got, `name="hostname" value="a71"`) {
		t.Errorf("the switch control does not name the a71 device:\n%s", got)
	}
	if !strings.Contains(got, `name="tag" value="tag:dev-infra-karolina"`) {
		t.Errorf("the switch control does not carry the candidate relay:\n%s", got)
	}
}

// TestExitNodesRendersB356_NoBannerWhenNothingIsStale — the "do not cry wolf" half:
// an empty row set must render no banner at all, or the page trains the operator to
// ignore it.
func TestExitNodesRendersB356_NoBannerWhenNothingIsStale(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes":           []stubExitNodeInfo{},
		"TotalCount":      0,
		"HealthyCount":    0,
		"IPv6":            stubIPv6Facts{},
		"ControlURL":      "https://head.example.com",
		"SSHKeyPath":      "/ssh-sync/id_ed25519",
		"Page":            "admin/exit_nodes",
		"Title":           "Exit nodes",
		"StalePrefs":      []stubStaleExitPref{},
		"StalePrefsCount": 0,
		"StalePrefsHuman": 0,
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	if strings.Contains(buf.String(), "exit_nodes.prefix_owner.stale_pref_title") {
		t.Errorf("the stale-preference banner rendered with no stale rows:\n%s", buf.String())
	}
}

// TestExitNodesRendersB81_ResolvedSSHTarget pins the headline B81
// fix: a row whose stored ssh_target is empty but TailscaleIP is
// set shows the RESOLVED value (`root@<tailscale_ip>`) in the SSH
// column, not a "—" placeholder. The pre-B81 column only looked
// at the stored value and would render "—" for exactly this row,
// making it impossible to predict what the next sync would hit
// (the operator had to wait for the next sync to fail and read
// the audit log to discover the actual host).
func TestExitNodesRendersB81_ResolvedSSHTarget(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes": []stubExitNodeInfo{
			{
				NodeID:            "1",
				Hostname:          "relay-1",
				TailscaleIP:       "100.64.0.10",
				SSHTarget:         "", // empty → B81 fallback
				ResolvedSSHTarget: "root@100.64.0.10",
				SSHTargetAuto:     true,
				Enabled:           true,
			},
		},
		"TotalCount":   1,
		"HealthyCount": 1,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "root@100.64.0.10") {
		t.Errorf("resolved ssh_target must render in the SSH column, got:\n%s", got)
	}
	// The "auto (Tailscale IP)" badge must be present — the
	// operator needs to know the row is using the B81 fallback
	// and the stored ssh_target is empty.
	if !strings.Contains(got, "exit_nodes.ssh_target_auto_badge") {
		t.Errorf("B81 auto badge i18n key must render when SSHTargetAuto=true, got:\n%s", got)
	}
}

// TestExitNodesRendersB292_SSHKeyWarning pins the other half of the SSH column:
// a row whose key cannot be used must carry the warning badge with the effective
// path and the reason, and a row with a usable key must NOT (a permanent badge
// would be noise and would train the operator to ignore it).
func TestExitNodesRendersB292_SSHKeyWarning(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes": []stubExitNodeInfo{
			{
				NodeID:              "1",
				Hostname:            "exit-node-vps",
				TailscaleIP:         "100.64.0.1",
				Enabled:             true,
				EffectiveSSHKeyPath: "/ssh-sync/id_ed25519",
				SSHKeyState:         "missing",
				SSHKeyNote:          "ssh key not found: /ssh-sync/id_ed25519 — /ssh-sync/id_ed25519 is the CONTAINER default",
			},
			{
				NodeID:              "2",
				Hostname:            "healthy-relay",
				TailscaleIP:         "100.64.0.2",
				ResolvedSSHTarget:   "root@100.64.0.2",
				Enabled:             true,
				EffectiveSSHKeyPath: "/var/lib/skygate/ssh/id_ed25519",
				SSHKeyState:         "ok",
			},
		},
		"TotalCount":   2,
		"HealthyCount": 2,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/var/lib/skygate/ssh/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "exit_nodes.ssh_key.badge") {
		t.Errorf("the SSH key badge must render for a row whose key is unusable, got:\n%s", got)
	}
	if !strings.Contains(got, "/ssh-sync/id_ed25519") {
		t.Errorf("the badge must name the effective key path the sync will use, got:\n%s", got)
	}
	if !strings.Contains(got, "CONTAINER default") {
		t.Errorf("the badge tooltip must carry the reason and the fix, got:\n%s", got)
	}
	// Exactly one badge: the healthy row must not have one.
	if n := strings.Count(got, "exit_nodes.ssh_key.badge"); n != 1 {
		t.Errorf("the SSH key badge rendered %d times, want 1 (only the unusable row)", n)
	}
}

// TestExitNodesRendersB81_OperatorOverrideWins pins the priority:
// when the operator has set ssh_target explicitly (e.g. karolina's
// port 18022), the resolved value MUST be the operator's override
// — NOT the B81 auto-fallback. This is the "karolina regression"
// test: a refactor that accidentally lets the auto-fallback
// shadow the operator's non-default port would silently lose the
// port and start ssh'ing to port 22 on karolina (which karolina
// doesn't listen on).
func TestExitNodesRendersB81_OperatorOverrideWins(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes": []stubExitNodeInfo{
			{
				NodeID:            "2",
				Hostname:          "karolina",
				TailscaleIP:       "100.64.0.20",
				SSHTarget:         "root@karolina.example.com:18022",
				ResolvedSSHTarget: "root@karolina.example.com:18022",
				SSHTargetAuto:     false,
				Enabled:           true,
			},
		},
		"TotalCount":   1,
		"HealthyCount": 1,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	// Operator's non-default port must be in the rendered HTML.
	if !strings.Contains(got, "root@karolina.example.com:18022") {
		t.Errorf("operator override (port 18022) must render, got:\n%s", got)
	}
	// The "Use Tailscale IP" button must NOT render when stored
	// and resolved values match (no migration needed).
	if strings.Contains(got, "/admin/exit-nodes/use-ts-ip") {
		t.Errorf("use-ts-ip button must NOT render when stored == resolved, got:\n%s", got)
	}
}

// TestExitNodesRendersB81_UseTailscaleIPButton shows up when
// stored differs from resolved. The classic v0.33.1-era case:
// ssh_target = "root@<firewalled-public-ip>:22" (a public IP
// the operator's firewall doesn't forward) but tailscale_ip
// is "100.64.0.10" (always reachable). The B81
// fallback would mask the broken override silently, but the
// button makes the migration explicit.
func TestExitNodesRendersB81_UseTailscaleIPButton(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes": []stubExitNodeInfo{
			{
				NodeID:            "3",
				Hostname:          "relay-3",
				TailscaleIP:       "100.64.0.30",
				SSHTarget:         "root@198.51.100.30:22", // firewalled public IP (RFC 5737 docs)
				ResolvedSSHTarget: "root@100.64.0.30",      // B81 fallback
				SSHTargetAuto:     false,                   // SSHTarget is set, so not auto
				Enabled:           true,
			},
		},
		"TotalCount":   1,
		"HealthyCount": 1,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	// The button must render (the operator needs a way to fix
	// the broken override).
	if !strings.Contains(got, "/admin/exit-nodes/use-ts-ip") {
		t.Errorf("use-ts-ip button must render when stored != resolved, got:\n%s", got)
	}
	// The hidden node_id must be present so the handler can
	// resolve the row.
	if !strings.Contains(got, `value="3"`) {
		t.Errorf("hidden node_id=3 must render in the form, got:\n%s", got)
	}
	// 2026-08-18 (B132): the button label i18n key changed
	// from "exit_nodes.ssh_target_use_ts_ip" (long form,
	// pre-B132 button was icon-only with the long form in
	// the title attribute) to "exit_nodes.use_ts_ip_short"
	// (the visible button label, prepended to the Tailscale
	// IP for self-explanatory UX). The title attribute
	// still uses the explanatory "use_ts_ip_help_tooltip" key.
	// Pin either of the two i18n keys as proof the button
	// rendered (back-compat with pre-B132 templates + new
	// B132 templates).
	if !strings.Contains(got, "exit_nodes.use_ts_ip_short") &&
		!strings.Contains(got, "exit_nodes.ssh_target_use_ts_ip") {
		t.Errorf("use-ts-ip button i18n key must render, got:\n%s", got)
	}
}

// TestExitNodesRendersB81_FormHelperText pins the add-form
// helper text. The pre-B81 form had no hint about leaving
// ssh_target empty, so operators either (a) typed a public IP
// that turned out to be firewalled, or (b) left it empty and
// were surprised when SyncAdvertisedRoutes fell back to
// nodeHostname (which doesn't resolve for typical exit-nodes).
// B81 makes "leave empty = Tailscale IP" the documented and
// supported path; this test pins the helper text so a future
// refactor that drops it re-introduces the v0.33.1 UX bug.
func TestExitNodesRendersB81_FormHelperText(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes":        []stubExitNodeInfo{},
		"TotalCount":   0,
		"HealthyCount": 0,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "exit_nodes.form_ssh_target_help") {
		t.Errorf("form ssh_target helper text must render, got:\n%s", got)
	}
	if !strings.Contains(got, "exit_nodes.form_ssh_target_placeholder") {
		t.Errorf("form ssh_target placeholder i18n key must render, got:\n%s", got)
	}
}

// TestExitNodesRendersB81_DisabledRowHidesButton pins that
// the "Use Tailscale IP" button does NOT render on disabled
// rows. The PostAdminExitNodeUseTailscaleIP handler refuses
// to touch disabled rows (it would change a row the operator
// explicitly turned off into a row that participates in the
// next sync) — the button must mirror that contract.
func TestExitNodesRendersB81_DisabledRowHidesButton(t *testing.T) {
	tpl := loadExitNodesBody(t)
	data := map[string]any{
		"Nodes": []stubExitNodeInfo{
			{
				NodeID:            "4",
				Hostname:          "off-relay",
				TailscaleIP:       "100.64.0.40",
				SSHTarget:         "root@broken.example.com:22",
				ResolvedSSHTarget: "root@100.64.0.40",
				SSHTargetAuto:     false,
				Enabled:           false, // operator turned this off
			},
		},
		"TotalCount":   1,
		"HealthyCount": 0,
		"IPv6":         stubIPv6Facts{},
		"ControlURL":   "https://head.example.com",
		"SSHKeyPath":   "/ssh-sync/id_ed25519",
		"Page":         "admin/exit_nodes",
		"Title":        "Exit nodes",
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-exit_nodes", data); err != nil {
		t.Fatalf("render body: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "/admin/exit-nodes/use-ts-ip") {
		t.Errorf("use-ts-ip button must NOT render on disabled rows, got:\n%s", got)
	}
}
