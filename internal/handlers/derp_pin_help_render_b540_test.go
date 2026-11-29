// derp_pin_help_render_b540_test.go — B540 (2026-11-29).
//
// The «how do I pin a client to this relay» block on /admin/derp was never executed by any test, and
// it shipped two traps: a LITERAL region id (`force-prefer-derp 900`) and, under a «Постоянно»
// label, `sudo tailscale set --netfilter-mode=...` — a netfilter flag unrelated to DERP preference,
// with a `...` an operator could paste. The block is now a partial, and this file executes it with a
// REAL `admin.DerpStatus`, the same way the B448 test executes the relays page.
package handlers

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"skygate/internal/feature/admin"
)

func loadDerpPinHelp(t *testing.T) *template.Template {
	t.Helper()
	data, err := templatesFS.ReadFile("templates/admin/derp_partials.html")
	if err != nil {
		t.Fatalf("read partial: %v", err)
	}
	tpl, err := template.New("test").Funcs(template.FuncMap{
		"t":  func(key string, args ...any) string { return key },
		"th": func(key string, args ...any) template.HTML { return template.HTML(key) },
	}).Parse(string(data))
	if err != nil {
		t.Fatalf("parse partial: %v", err)
	}
	return tpl
}

// TestB540_PinHelpUsesTheMeasuredRegion — the command must name the region this install measured.
func TestB540_PinHelpUsesTheMeasuredRegion(t *testing.T) {
	tpl := loadDerpPinHelp(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "derp-pin-help",
		admin.DerpStatus{RegionID: "902", RegionCode: "fra", RegionName: "Frankfurt"}); err != nil {
		t.Fatalf("render derp-pin-help: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "force-prefer-derp 902") {
		t.Error("the pin command does not carry the measured region")
	}
	if strings.Contains(got, "force-prefer-derp 900") {
		t.Error("the literal region 900 is back — it is right on exactly one install")
	}
	if !strings.Contains(got, "Frankfurt (fra:902)") {
		t.Error("the mobile instruction does not name the measured region")
	}
	if !strings.Contains(got, "derp.pin_perm_body") {
		t.Error("the honest «permanent» explanation is missing (the test funcmap prints the key)")
	}
}

// TestB540_PinHelpRefusesToInventACommand — with no measured region there is no command to give,
// and saying so is the only honest answer.
func TestB540_PinHelpRefusesToInventACommand(t *testing.T) {
	tpl := loadDerpPinHelp(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "derp-pin-help", admin.DerpStatus{}); err != nil {
		t.Fatalf("render derp-pin-help without a region: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "force-prefer-derp") {
		t.Error("a command is offered even though no region was measured")
	}
	if !strings.Contains(got, "derp.pin_no_region") {
		t.Error("the block does not explain why there is no command")
	}
}

// TestB540_ThePlaceholderCommandIsGone pins the defect itself: the RENDERED block must not offer
// `tailscale set --netfilter-mode=...` — it is the command an operator would have pasted, under a
// «Постоянно» label, and it changes packet filtering rather than DERP preference. The check runs on
// the rendered output on purpose: the templates still NAME the old command in a comment explaining
// why it is gone, and a text scan over the files could not tell a note from an instruction.
func TestB540_ThePlaceholderCommandIsGone(t *testing.T) {
	tpl := loadDerpPinHelp(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "derp-pin-help",
		admin.DerpStatus{RegionID: "902", RegionCode: "fra", RegionName: "Frankfurt"}); err != nil {
		t.Fatalf("render derp-pin-help: %v", err)
	}
	got := buf.String()
	if strings.Contains(got, "--netfilter-mode") {
		t.Error("the block prints the netfilter placeholder under a DERP-pinning label")
	}
	if strings.Contains(got, "tailscale set") {
		t.Error("the block still offers `tailscale set …` as a way to pin a DERP — it does not do that")
	}
	if !strings.Contains(got, "derp.pin_perm_body") {
		t.Error("the honest replacement for the fake «permanent» command is missing")
	}
}
