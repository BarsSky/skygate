// headscale_page_render_b541_test.go — B541 (2026-11-29).
//
// The card now shows TWO addresses with their own labels, and its red banner is reserved for a
// measured client-side defect. This file renders the real template against the real view (the
// B539 harness), because the operator's complaint was about what the PAGE says — a Go-only test
// could pass while the page still announced the wrong thing.
package handlers

import (
	"bytes"
	"strings"
	"testing"

	"skygate/internal/feature/admin"
	"skygate/internal/headscale"
)

// TestB541_CardShowsTheAPINameAndTheClientNameApart — the two addresses must never share a label.
func TestB541_CardShowsTheAPINameAndTheClientNameApart(t *testing.T) {
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: headscale.ServiceRunning,
		APIOK: true, ServerVersion: "0.29.7",
		APIURL:       "http://127.0.0.1:50444",
		ControlURL:   "https://head.example.com",
		ControlHost:  "head.example.com",
		ClientSource: "control_url_env",
		ResolvedIPs:  []string{"45.15.185.140"},
		LocalIPs:     []string{"45.15.185.140", "172.17.0.1"},
	}
	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", headscaleRenderData(svc)); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"headscale_service.fact_api_url",     // the panel's own pipe, labelled as such
		"headscale_service.fact_control_url", // and the client-facing one, separately
		"http://127.0.0.1:50444",
		"https://head.example.com",
		"headscale_service.fact_client_source_control_url_env",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the card is missing %q", want)
		}
	}
	if strings.Contains(got, "headscale_service.name_mismatch") {
		t.Error("a healthy install with a matching client name rendered the name-mismatch banner")
	}
	if strings.Contains(got, "headscale_service.client_unmeasured") {
		t.Error("a configured client name still rendered 'not measured'")
	}
}

// TestB541_UnmeasuredClientNameIsNeutralNotRed — the operator's exact state: the panel knows only
// its own API address. The page must say so in an INFO line, never in the red "clients cannot
// reach headscale" voice, and it must name the setting that fixes the measurement.
func TestB541_UnmeasuredClientNameIsNeutralNotRed(t *testing.T) {
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: headscale.ServiceRunning,
		APIOK: true, ServerVersion: "0.29.7",
		APIURL:           "http://127.0.0.1:50444",
		ClientUnmeasured: true,
		ClientSource:     "none",
		LocalIPs:         []string{"100.64.0.20", "45.15.185.140"},
	}
	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", headscaleRenderData(svc)); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "headscale_service.client_unmeasured") {
		t.Error("the card does not say that the client-facing address was not measured")
	}
	if !strings.Contains(got, "headscale_service.client_unmeasured_short") {
		t.Error("the control-address row does not show an explicit «not configured» instead of a value")
	}
	if strings.Contains(got, "headscale_service.name_mismatch") || strings.Contains(got, "headscale_service.loopback_control") {
		t.Error("an UNMEASURED client name produced a red verdict — «not measured» is a fact about the check, not about the product")
	}
}

// TestB541_LoopbackClientNameIsARedBanner — the other direction: a client name that resolves only
// to loopback IS a defect and must be reported, with its own key (not the DNS-mismatch one).
func TestB541_LoopbackClientNameIsARedBanner(t *testing.T) {
	svc := admin.HeadscaleServiceView{}
	svc.Facts = headscale.ServiceFacts{
		Manager: "systemd", Unit: "headscale", State: headscale.ServiceRunning, APIOK: true,
		APIURL:       "http://127.0.0.1:50444",
		ControlURL:   "http://127.0.0.1:50444",
		ControlHost:  "127.0.0.1",
		ClientSource: "control_url_env",
		ResolvedIPs:  []string{"127.0.0.1"},
		LoopbackOnly: true,
	}
	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale", headscaleRenderData(svc)); err != nil {
		t.Fatalf("render: %v", err)
	}
	got := buf.String()
	if !strings.Contains(got, "headscale_service.loopback_control") {
		t.Error("a client name resolving only to loopback is not reported")
	}
	if strings.Contains(got, "headscale_service.name_mismatch") {
		t.Error("loopback-only was reported as 'points elsewhere' — two different defects, two different fixes")
	}
}
