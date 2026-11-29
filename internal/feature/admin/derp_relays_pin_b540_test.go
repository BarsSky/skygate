// derp_relays_pin_b540_test.go — B540 (2026-11-29).
//
// Operator: «для закрепления необходимо переходить на другую страницу что не удобно». To pin a
// device to a relay the operator had to leave /admin/derp/relays and read a FIXED block on
// /admin/derp, which printed `sudo tailscale debug force-prefer-derp 900` — a literal region id.
// That is correct on exactly one install; on the next one it names a region that does not exist
// (or, worse, somebody else's relay). Two more traps lived in the same block: under
// «Постоянно (через node-attrs)» it showed `sudo tailscale set --netfilter-mode=...` (a netfilter
// flag, unrelated to DERP preference, with a pasteable `...`), and the mobile line named a region
// by hand.
//
// These tests pin the RULE that replaces the constant: the command is built from the row's own
// region, and only for a row a client could actually be pinned to.
package admin

import (
	"strings"
	"testing"

	"skygate/internal/derphealth"
	"skygate/internal/i18n"
)

// TestB540_PinCommandUsesTheRowsOwnRegion — the whole point: the region comes from the row.
func TestB540_PinCommandUsesTheRowsOwnRegion(t *testing.T) {
	st := RelayMapStatus{
		RegionID: 902, Kind: derphealth.RelayKindNode, Published: true, Enabled: true,
	}
	got := relayPinCommand(st)
	want := "sudo tailscale debug force-prefer-derp 902"
	if got != want {
		t.Fatalf("pin command = %q, want %q (the row's region, not a constant)", got, want)
	}
	if strings.Contains(got, "900") {
		t.Fatal("the command still carries the old literal region 900")
	}
}

// TestB540_PinCommandRefusesRowsAClientCannotUse — each branch is a way the old fixed block lied.
func TestB540_PinCommandRefusesRowsAClientCannotUse(t *testing.T) {
	cases := []struct {
		name string
		st   RelayMapStatus
	}{
		{"not published", RelayMapStatus{RegionID: 902, Kind: derphealth.RelayKindNode}},
		{"derpmap document", RelayMapStatus{RegionID: 902, Kind: derphealth.RelayKindDerpMap, Published: true}},
		{"unrelated path", RelayMapStatus{RegionID: 902, Kind: derphealth.RelayKindOtherPath, Published: true}},
		{"no region measured", RelayMapStatus{Kind: derphealth.RelayKindNode, Published: true}},
	}
	for _, c := range cases {
		if got := relayPinCommand(c.st); got != "" {
			t.Errorf("%s: pin command = %q, want none — pinning a client to a relay the map does not carry leads nowhere", c.name, got)
		}
	}
}

// TestB540_FlashCodesBecomeSentences — the page printed the CODE («added», «test_3=245ms») as if
// it were a message, in both languages. The success half never had i18n keys at all.
func TestB540_FlashCodesBecomeSentences(t *testing.T) {
	if i18n.GlobalCatalog == nil {
		i18n.SetGlobal(i18n.New())
	}
	const lang = "ru"
	for _, code := range []string{"added", "updated", "deleted", "toggled"} {
		got := relayFlashText(lang, code)
		if got == "" || got == code {
			t.Errorf("code %q is printed verbatim (%q) — the operator reads an identifier, not a message", code, got)
		}
	}
	if got := relayFlashText(lang, "test_7=245ms"); !strings.Contains(got, "7") || !strings.Contains(got, "245") {
		t.Errorf("per-relay test flash lost the row id or the latency: %q", got)
	}
	if got := relayFlashText(lang, "test_all_2_3"); !strings.Contains(got, "2") || !strings.Contains(got, "3") {
		t.Errorf("test-all flash lost the counts: %q", got)
	}
	// An unknown code must survive: swallowing it would turn a future message into silence.
	if got := relayFlashText(lang, "some_future_code"); got != "some_future_code" {
		t.Errorf("unknown code %q was rewritten to %q", "some_future_code", got)
	}
}

// TestB540_ErrCodesAreTranslatedInTheHandler pins the migration of the error half out of the
// template: a known code becomes its sentence, an unknown one is passed through so a new error is
// still visible.
func TestB540_ErrCodesAreTranslatedInTheHandler(t *testing.T) {
	if i18n.GlobalCatalog == nil {
		i18n.SetGlobal(i18n.New())
	}
	const lang = "ru"
	known := relayErrText(lang, "bad_id")
	if known == "" || known == "bad_id" {
		t.Errorf("known error code was not translated: %q", known)
	}
	if got := relayErrText(lang, ""); got != "" {
		t.Errorf("an empty code produced %q, want an empty flash", got)
	}
	if got := relayErrText(lang, "unknown_code"); got != "unknown_code" {
		t.Errorf("unknown error code %q became %q — a new error would vanish", "unknown_code", got)
	}
}
