// derp_relays_pin_render_b540_test.go — B540 (2026-11-29).
//
// The pin command is DATA the page prints, so it is pinned where the operator sees it: the map
// table on /admin/derp/relays must carry a command built from THAT row's region, must say plainly
// when a row cannot be pinned to, and must offer «Проверить все». This file EXECUTES the real
// template (same loader as the B448 test), so a field the handler stops passing shows up here and
// not as a dead page.
package handlers

import (
	"bytes"
	"strings"
	"testing"

	"skygate/internal/derphealth"
	"skygate/internal/feature/admin"
)

func renderDerpRelaysWithStatuses(t *testing.T, statuses []admin.RelayMapStatus) string {
	t.Helper()
	tpl := loadDerpRelaysBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-derp_relays", derpRelaysRenderData(nil, statuses)); err != nil {
		t.Fatalf("render body-admin-derp_relays: %v", err)
	}
	return buf.String()
}

// TestB540_MapTablePrintsTheRowsPinCommand — a published relay gets the command for ITS region.
func TestB540_MapTablePrintsTheRowsPinCommand(t *testing.T) {
	got := renderDerpRelaysWithStatuses(t, []admin.RelayMapStatus{{
		RegionID: 902, Host: "mow2.example.com", URL: "https://mow2.example.com:443",
		Enabled: true, Published: true, Via: "192.0.2.11:443",
		Kind: derphealth.RelayKindNode, Endpoint: "mow2.example.com:443", Probe: "OK",
		PinCommand: "sudo tailscale debug force-prefer-derp 902",
	}})
	if !strings.Contains(got, "sudo tailscale debug force-prefer-derp 902") {
		t.Error("the page does not print the pin command for a published relay — the operator is sent to another page again")
	}
	if strings.Contains(got, "force-prefer-derp 900") {
		t.Error("the page still prints the hardcoded region 900")
	}
	if !strings.Contains(got, "derp.relays_pin_scope") {
		t.Error("the pin column lost the note about how long the command lasts (the test funcmap prints the key)")
	}
	if !strings.Contains(got, `action="/admin/derp/relays/test-all"`) {
		t.Error("the «Test all» control is missing — the legacy form keeps being the only place that probes every relay")
	}
}

// TestB540_UnpinnableRowsSaySo — a relay the map does not carry must not get a command; it gets a
// sentence instead, because a pin to an unpublished relay is a slower path to the next one.
func TestB540_UnpinnableRowsSaySo(t *testing.T) {
	got := renderDerpRelaysWithStatuses(t, []admin.RelayMapStatus{{
		RegionID: 900, Host: "relay.example.com", URL: "https://relay.example.com:443",
		Enabled: false, Published: false, Reason: "row is disabled",
		Kind: derphealth.RelayKindNode, Endpoint: "relay.example.com:443", Probe: "not probed — the row is disabled",
	}})
	if !strings.Contains(got, "derp.relays_pin_na") {
		t.Error("an unpinnable row does not say why there is no command")
	}
	if strings.Contains(got, "force-prefer-derp") {
		t.Error("an unpublished relay still offers a pin command")
	}
}
