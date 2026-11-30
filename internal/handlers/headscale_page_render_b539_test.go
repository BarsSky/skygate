// headscale_page_render_b539_test.go — B539 (v1.5.290).
//
// THE PAGE WAS DEAD ON THE LIVE INSTALL, AND NOTHING EVER EXECUTED THAT TEMPLATE:
//
//	render: template: layout.html:370:2: executing "layout" at <error calling renderBody>:
//	template: headscale.html:118:7: executing "body-admin-headscale" at <.PostRestartText>:
//	can't evaluate field PostRestartText in type admin.headscaleServiceView
//
// The post-restart verdict was resolved to TEXT and put in the PAGE-DATA map, but the card reads
// it inside `{{with .Service}}`, where `.` is the service VIEW. That difference is fatal, not
// cosmetic: a missing MAP key prints "<no value>", a missing STRUCT field is a hard execution error
// and html/template aborts the whole layout — one wrong dot took down the entire page.
//
// Existing guards could not see it, because every one of them looks at TEXT: an i18n key grep, a Go
// test over the table rows, a render test of a different page. The relays page had already paid for
// exactly this class in B448 and fixed it by EXECUTING the real template with the real model; this
// file does the same for the headscale page, which is why `internal/feature/admin` exports
// `HeadscaleServiceView` (a type alias, so the test sees the REAL field set).
package handlers

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
	"time"

	"skygate/internal/feature/admin"
	"skygate/internal/headscale_version"
)

// loadHeadscaleBody parses the page with the same funcmap surface it uses in production (t, th,
// dt/dts/dtd). A helper registered in production but missing here fails the test, not the
// operator's page.
func loadHeadscaleBody(t *testing.T) *template.Template {
	t.Helper()
	data, err := templatesFS.ReadFile("templates/admin/headscale.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	tpl, err := template.New("test").Funcs(template.FuncMap{
		"t":        func(key string, args ...any) string { return key },
		"tf":       func(key string, args ...any) string { return key }, // B543: the page formats with tf
		"th":       func(key string, args ...any) template.HTML { return template.HTML(key) },
		"dt":       func(t time.Time) string { return t.Format(time.RFC3339) },
		"dts":      func(t time.Time) string { return t.Format(time.RFC3339) },
		"dtd":      func(t time.Time) string { return t.Format("2006-01-02") },
		"safeHTML": func(s string) template.HTML { return template.HTML(s) },
	}).Parse(string(data))
	if err != nil {
		t.Fatalf("parse template: %v", err)
	}
	return tpl
}

// headscaleRenderData is the context the handler passes to `body-admin-headscale`, with the service
// card bound to a REAL view value. Shape, not content: the point is that every field the template
// reads must exist on the model, not that this file predicts the measurement.
func headscaleRenderData(svc admin.HeadscaleServiceView) map[string]any {
	return map[string]any{
		"Page":         "admin/headscale",
		"Title":        "headscale",
		"StateKey":     "headscale.state_ok",
		"StateText":    "ok",
		"MonitorOK":    true,
		"Pinned":       "0.26.1",
		"Version":      headscale_version.ServerVersionStatus{},
		"Latest":       headscale_version.Release{TagName: "0.26.1"},
		"Update":       false,
		"Breaking":     false,
		"CheckedAt":    time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC),
		"History":      []headscale_version.HeadscaleReleaseRecord{{Version: "0.26.1"}},
		"Service":      svc,
		"FlashSuccess": "",
		"FlashError":   "",
	}
}

// TestB539_HeadscaleServiceCardExecutesWithTheRealView is the crash itself: the card must execute
// against the exported view, so a field the template reads but the struct does not have is a test
// failure instead of a dead page.
func TestB539_HeadscaleServiceCardExecutesWithTheRealView(t *testing.T) {
	tpl := loadHeadscaleBody(t)
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale",
		headscaleRenderData(admin.HeadscaleServiceView{})); err != nil {
		t.Fatalf("the headscale page does not execute against its own view: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		`id="service"`, // the card is part of the rendered page
		`action="/admin/headscale/service/check"`, // and it still offers the measurement
		`action="/admin/headscale/service/restart"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the rendered page is missing %q", want)
		}
	}
}

// TestB539_PostRestartTextIsReadFromTheView pins WHERE the verdict is read from, which is the whole
// defect: the page must print the value carried by the VIEW, and must print nothing when the view
// carries nothing. Moving the text back into page data therefore turns this test red — the marker
// simply disappears from the output — instead of shipping another dead page.
func TestB539_PostRestartTextIsReadFromTheView(t *testing.T) {
	const marker = "служба отвечает: активна и API отвечает"
	tpl := loadHeadscaleBody(t)

	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale",
		headscaleRenderData(admin.HeadscaleServiceView{PostRestartText: marker})); err != nil {
		t.Fatalf("render with a verdict on the view: %v", err)
	}
	if !strings.Contains(buf.String(), marker) {
		t.Error("the page does not print the verdict carried by the view — it is read from somewhere else again")
	}
	if !strings.Contains(buf.String(), "headscale_service.post_restart") {
		t.Error("the card lost the post-restart line label — the operator cannot tell what the verdict describes")
	}

	buf.Reset()
	if err := tpl.ExecuteTemplate(&buf, "body-admin-headscale",
		headscaleRenderData(admin.HeadscaleServiceView{})); err != nil {
		t.Fatalf("render without a verdict: %v", err)
	}
	if strings.Contains(buf.String(), marker) {
		t.Error("an empty view still printed a verdict — the block is not reading the field")
	}
}
