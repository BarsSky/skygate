package handlers

// devices_render_b549_test.go — B549 (2026-12-05)
//
// THE PAGE did not lie about the operator's phone: it simply had no way to say
// that the peer was ONLINE in the control plane while its WireGuard handshake had
// never completed (live: rx=0/tx=3588, LastHandshake=0001-01-01, `tailscale ping`
// answering over DISCO in 122 ms). Nothing it sent ever left, so no exit node
// could carry it — and the table read «online».
//
// These tests EXECUTE the real body template and pin three things:
//
//	1. a device whose tunnel never came up carries its own badge, next to «online»;
//	2. the banner names the devices and is absent when there are none (a permanent
//	   banner trains the operator to ignore the one that matters);
//	3. a device with a healthy tunnel gets NO badge — silence is the healthy state.
//
// The page-data keys are the production ones (`DataPlaneByIP`, `DataPlaneNever`);
// the helper extending b498RenderWith lives in devices_exitpin_render_b497_test.go.

import (
	"bytes"
	"strings"
	"testing"

	"skygate/internal/cluster"
)

// b549Render runs the REAL admin/devices body with the B549 page data.
func b549Render(t *testing.T, rows []b497Row, byIP map[string]any, never []string) string {
	t.Helper()
	extra := map[string]any{}
	if byIP != nil {
		extra["DataPlaneByIP"] = byIP
	}
	if never != nil {
		extra["DataPlaneNever"] = never
	}
	return b498RenderData(t, rows, nil, nil, extra)
}

// TestB549_DevicesPageMarksAnOnlineDeviceWithNoTunnel — the operator's exact row:
// online in the control plane, never handshaked. The badge must be rendered and
// must say «no tunnel», and the banner must name the device.
func TestB549_DevicesPageMarksAnOnlineDeviceWithNoTunnel(t *testing.T) {
	rows := []b497Row{{
		ID: "198", Hostname: "skybars-1", UserName: "skyadmin",
		IPAddresses: []string{"100.64.0.10"}, Online: true,
	}}
	byIP := map[string]any{
		"100.64.0.10": cluster.PeerDataPlane{State: cluster.DataPlaneNever, TxBytes: 3588},
	}
	got := b549Render(t, rows, byIP, []string{"skybars-1"})
	for _, want := range []string{
		"devices.dataplane_never",      // the badge text key
		"devices.dataplane_never_help", // and its explanation
		"devices.dataplane_banner",     // the page-level sentence
		"devices.dataplane_banner_help",
		"skybars-1", // the banner names the device
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the page must render %q for a device whose tunnel never came up, got:\n%s", want, got)
		}
	}
}

// TestB549_HealthyTunnelRendersNoBadgeAndNoBanner — the other direction: a device
// with a completed handshake must not be marked, and an empty «never» list must
// not render the banner at all.
func TestB549_HealthyTunnelRendersNoBadgeAndNoBanner(t *testing.T) {
	rows := []b497Row{{
		ID: "3", Hostname: "emilia", UserName: "skyadmin",
		IPAddresses: []string{"100.64.0.3"}, Online: true,
	}}
	byIP := map[string]any{
		"100.64.0.3": cluster.PeerDataPlane{State: cluster.DataPlaneOK, RxBytes: 1, TxBytes: 2},
	}
	got := b549Render(t, rows, byIP, []string{})
	for _, forbidden := range []string{
		"devices.dataplane_never",
		"devices.dataplane_stale",
		"devices.dataplane_banner",
	} {
		if strings.Contains(got, forbidden) {
			t.Errorf("a healthy tunnel must not render %q, got:\n%s", forbidden, got)
		}
	}
	if strings.Contains(got, "emilia</code>") == false {
		t.Fatalf("the healthy row itself must still render (sanity), got:\n%s", got)
	}
}

// TestB549_StaleTunnelIsItsOwnSentence — a handshake that stopped is NOT «never»:
// it tells the operator the tunnel worked before, which is a different check
// (clients asleep vs a client that never connected at all).
func TestB549_StaleTunnelIsItsOwnSentence(t *testing.T) {
	rows := []b497Row{{
		ID: "24", Hostname: "a71", UserName: "skyadmin",
		IPAddresses: []string{"100.64.0.19"}, Online: true,
	}}
	byIP := map[string]any{
		"100.64.0.19": cluster.PeerDataPlane{State: cluster.DataPlaneStale},
	}
	got := b549Render(t, rows, byIP, nil)
	if !strings.Contains(got, "devices.dataplane_stale") {
		t.Errorf("a stale tunnel must render its own badge, got:\n%s", got)
	}
	if strings.Contains(got, "devices.dataplane_never") || strings.Contains(got, "devices.dataplane_banner") {
		t.Errorf("a stale tunnel must not be reported as «never», got:\n%s", got)
	}
}

// TestB549_UnreadableStatusRendersNothing — when `tailscale status --json` cannot
// be read, adminDataPlane passes nil maps and the page must render exactly as it
// did before this block: an unreadable measurement is not an accusation (B538's
// rule, applied to the data plane).
func TestB549_UnreadableStatusRendersNothing(t *testing.T) {
	rows := []b497Row{{
		ID: "198", Hostname: "skybars-1", IPAddresses: []string{"100.64.0.10"}, Online: true,
	}}
	got := b549Render(t, rows, nil, nil)
	for _, forbidden := range []string{"devices.dataplane_never", "devices.dataplane_banner"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("an unreadable status must not accuse: %q rendered, got:\n%s", forbidden, got)
		}
	}
	var buf bytes.Buffer
	_ = buf // keeps the "renders at all" assertion explicit below
	if !strings.Contains(got, "skybars-1") {
		t.Fatalf("the row must still render without the data-plane data, got:\n%s", got)
	}
}
