package handlers

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	htmlpkg "html"
	"html/template"
	"io"
	"io/fs"
	"path"
	"strings"

	"skygate/internal/feature/admin"
	"skygate/internal/i18n"
	"skygate/internal/localtime"
)

//go:embed templates/*.html templates/*/*.html
var tplFS embed.FS

type Templates struct {
	t *template.Template
}

// LoadTemplates parses all templates and returns a renderer.
// Uses {{define "body-..."}} blocks for body content and a single "layout"
// template that calls {{renderBody .BodyTemplate .}} to inject the body.
//
// i18n: translations are resolved via the funcmap helpers `t` and `tf`,
// which read the per-request language from i18n.GlobalLang (atomic.Value).
// The caller (renderWithLayout / render) MUST call i18n.SetLang(lang)
// before ExecuteTemplate so the helpers see the right catalog.
// templateDict builds a map for a PARTIAL's arguments (B529, v1.5.288).
//
// WHY IT EXISTS: Go's template language has no literal constructor, and `{{template "x" .}}`
// passes exactly ONE value — so a partial that needs several (the preferred badge needs the rule
// row, the page root and two optional strings) could not exist, and the user rules page ended up
// with five DIVERGED copies of that badge. Odd argument counts and non-string keys are errors,
// not silent zero values: a partial called with the wrong shape must fail at the call site, where
// the fix is.
//
// It is a named function rather than a closure inside the FuncMap literal because LoadTemplates is
// a BUDGETED function (B525) — a closure there grows the budget of a function nobody can test.
func templateDict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("dict: odd number of arguments (%d)", len(kv))
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: argument %d is a key but is not a string", i)
		}
		m[key] = kv[i+1]
	}
	return m, nil
}

// templateFuncMap is every template helper, assembled once (B525, v1.5.288).
//
// It lives outside LoadTemplates because that function is budgeted: a helper is not the
// parser's business, and the ratchet caught the coupling when `dict` arrived (B529). A named
// function is also the only way to test a helper without building a template.
func templateFuncMap() template.FuncMap {
	return template.FuncMap{
		"t": func(key string) string {
			lang, _ := i18n.GlobalLang.Load().(string)
			return i18n.GlobalCatalog.T(lang, key)
		},
		"tf": func(key string, args ...any) string {
			lang, _ := i18n.GlobalLang.Load().(string)
			return i18n.GlobalCatalog.Tf(lang, key, args...)
		},
		// B529 (v1.5.288): `dict` builds a map for a PARTIAL's arguments. Go's template
		// language has no literal constructor, and `{{template "x" .}}` passes exactly ONE
		// value — so a partial that needs several (the preferred badge needs the rule row,
		// the page root and two optional strings) could not exist, and the user rules page
		// ended up with five DIVERGED copies of that badge instead of one. Odd argument
		// counts and non-string keys are errors, not silent zero values: a partial called
		// with the wrong shape must fail at the call site, where the fix is.
		"dict": templateDict,
		// B452: the page-data Title is resolved here, in ONE place, because every
		// handler writes it itself. Handled: a catalogue key (the B450 defect), a
		// known English literal (the pre-B452 debt), anything else verbatim.
		"pt":     resolvePageTitle,
		"safeJS": func(s string) template.JS { return template.JS(s) },
		// B508: `th` is the TRUSTED-MARKUP translate. Some catalogue strings carry
		// formatting on purpose — the help page teaches with <b>, <code> and
		// <a href> — and `t`/`tf` return a plain string, which html/template escapes,
		// so those strings used to reach the browser as literal markup («в открытую
		// висит html синтаксис»). `th` marks the CATALOGUE's own markup trusted while
		// escaping every ARGUMENT: an argument can come from the request (BaseURL is
		// built from the Host header), and the catalogue cannot.
		//
		// `t`/`tf` deliberately stay escaping — a plain-text page must not become a
		// way to inject tags — so this is opt-in per usage, not a change of default.
		"th": func(key string, args ...any) template.HTML {
			lang, _ := i18n.GlobalLang.Load().(string)
			if len(args) == 0 {
				return template.HTML(i18n.GlobalCatalog.T(lang, key))
			}
			esc := make([]any, len(args))
			for i, a := range args {
				esc[i] = htmlpkg.EscapeString(fmt.Sprint(a))
			}
			return template.HTML(i18n.GlobalCatalog.Tf(lang, key, esc...))
		},
		"safeHTML": func(s string) template.HTML { return template.HTML(s) },
		"dividefloat": func(a, b float64) float64 {
			if b == 0 {
				return 0
			}
			return a / b
		},
		// 2026-07-25: v0.28.4 — `tolower` for the
		// per-device exit-node form, which renders
		// `tag:exit-<hostname-lowercased>` as the
		// option value. The hostname in headscale is
		// the case-preserved givenName; the v0.28.0
		// tag convention is lowercase.
		"tolower": func(s string) string {
			return strings.ToLower(s)
		},
		"add": func(a, b int) int { return a + b },
		// v1.5.43: pagination helpers. divceil = ceil(a/b)
		// for the page-of-N counter; sub is the page-1 for
		// the prev-button href (already implied by add(.,-1)
		// but exposed as a named helper for readability).
		"divceil": func(a, b int) int {
			if b <= 0 {
				return 0
			}
			return (a + b - 1) / b
		},
		"sub": func(a, b int) int { return a - b },
		"usageLevel": func(count, max int) string {
			// Returns tag class for usage display: "danger" >75%, "warn" >50%, else "success".
			if max <= 0 {
				return "success"
			}
			if count*4 > max*3 {
				return "danger"
			}
			if count*2 > max {
				return "warn"
			}
			return "success"
		},
		// datetimeformat renders unix seconds in the INSTALL'S zone (B429) and
		// always carries the zone name, so a screenshot cannot be misread: the
		// pre-B429 helper hardcoded UTC, which is how a release made at 08:12
		// Moscow reached the operator as "05:12 UTC".
		"datetimeformat": localtime.FormatUnix,
		// dt / dts / dtd are the time.Time equivalents the templates use instead
		// of calling .Format inline (a raw .Format renders in the server's zone —
		// the whole defect this block closes). dts adds seconds, dtd is date-only.
		"dt":  localtime.Format,
		"dts": localtime.FormatSeconds,
		"dtd": localtime.FormatDate,
		// dtclock is the time-of-day only (job logs, step timings) — still in the
		// install's zone, because a log line rendered in the server's clock is the
		// same defect one level down.
		"dtclock": localtime.FormatClock,
		"dtz":     func() string { return localtime.Name() },
		"bytesfmt": func(n int64) string {
			const k = 1024
			if n >= 1024*1024 {
				return fmt.Sprintf("%.1f MB", float64(n)/float64(k*k))
			}
			if n >= 1024 {
				return fmt.Sprintf("%.1f KB", float64(n)/float64(k))
			}
			return fmt.Sprintf("%d B", n)
		},
		"renderBody": func(name string, data any) (template.HTML, error) {
			return template.HTML("<!-- placeholder -->"), nil
		},
		// 2026-08-04 v0.33.1: safeJSON wraps a Go string in a JS
		// string literal (with proper escaping for quotes,
		// newlines, and Cyrillic). Use this instead of safeJS
		// for catalog values that need to land in a JS context
		// — safeJS casts to template.JS which doesn't add
		// quotes, so `{{t "..." | safeJS}}` produced invalid
		// JS like `status.textContent = Синхронизация…;` (a
		// ReferenceError, not a string assignment). safeJSON
		// emits `"Синхронизация…"` — a valid JS string literal.
		// Internally just json.Marshal + cast, so all the
		// corner cases (quotes, newlines, backslashes, UTF-8)
		// are handled by the stdlib.
		"safeJSON": func(s string) template.JS {
			b, _ := json.Marshal(s)
			return template.JS(b)
		},
		// 2026-08-09 v0.33.1.26 — system_tests template
		// helpers. humanizeAgeSeconds renders a Unix-seconds
		// age as a short human string ("just now" / "5m
		// ago" / "2h ago" / "3d ago"). indexResultByName
		// looks up a test's status in a []SystemTestResult
		// slice by Name; used to highlight FAIL rows on
		// the /admin/system_tests page even when the page
		// is opened fresh (no LiveResults).
		"humanizeAgeSeconds": func(secs int64) string {
			if secs < 0 {
				secs = 0
			}
			if secs < 60 {
				return "just now"
			}
			if secs < 3600 {
				return fmt.Sprintf("%dm ago", secs/60)
			}
			if secs < 86400 {
				return fmt.Sprintf("%dh ago", secs/3600)
			}
			return fmt.Sprintf("%dd ago", secs/86400)
		},
		"indexResultByName": func(results any, name string) string {
			rs, ok := results.([]admin.SystemTestResult)
			if !ok {
				return ""
			}
			for _, r := range rs {
				if r.Name == name {
					return string(r.Status)
				}
			}
			return ""
		},
		// 2026-08-12 v1.3.8 (BL-18): hasPrefix is the
		// string-prefix check the backup.html template
		// uses to decide whether to show the
		// "Download from S3" button (only when
		// LastArchive starts with "s3://"). Built-in
		// sprig is not included in the project's
		// template funcmap (only t / tf / safeJS /
		// safeJSON / datetimeformat / bytesfmt / etc.
		// — see the t.Funcs block above), so we add
		// it explicitly. Cheap (one string compare)
		// and used on a single render path.
		"hasPrefix": func(s, prefix string) bool {
			return strings.HasPrefix(s, prefix)
		},
	}
}

func LoadTemplates() *Templates {
	t := template.New("root")

	// First pass: register renderBody placeholder so ParseFS doesn't fail.
	// We'll re-register with the real impl after parsing bodies.
	// B525 (v1.5.288): the helpers are assembled in their own function. LoadTemplates is a
	// BUDGETED function, and ~180 lines of funcmap inside it made the PARSER's size depend on
	// how many template helpers exist — the ratchet caught exactly that when `dict` was added.
	t.Funcs(templateFuncMap())

	// Collect body files (everything except layout.html)
	var bodyFiles []string
	entries, err := fs.ReadDir(tplFS, "templates")
	if err != nil {
		panic("read tplFS: " + err.Error())
	}
	for _, e := range entries {
		if e.IsDir() {
			sub, _ := fs.ReadDir(tplFS, path.Join("templates", e.Name()))
			for _, s := range sub {
				if strings.HasSuffix(s.Name(), ".html") {
					bodyFiles = append(bodyFiles, path.Join("templates", e.Name(), s.Name()))
				}
			}
		} else if strings.HasSuffix(e.Name(), ".html") && e.Name() != "layout.html" {
			bodyFiles = append(bodyFiles, path.Join("templates", e.Name()))
		}
	}

	// Parse all body files first — each {{define "body-..."}} becomes a named template.
	for _, f := range bodyFiles {
		if _, err := t.ParseFS(tplFS, f); err != nil {
			panic("parse " + f + ": " + err.Error())
		}
	}

	// Now overwrite renderBody with the real implementation. Funcs mutates
	// the template and returns it; subsequent ExecuteTemplate calls use the
	// updated funcmap.
	t.Funcs(template.FuncMap{
		"renderBody": func(name string, data any) (template.HTML, error) {
			base := strings.ReplaceAll(name, "/", "-")
			base = strings.TrimSuffix(base, ".html")
			defineName := "body-" + base
			var buf bytes.Buffer
			if err := t.ExecuteTemplate(&buf, defineName, data); err != nil {
				return "", err
			}
			return template.HTML(buf.String()), nil
		},
	})

	// Finally parse layout.html which {{define "layout"}} and uses {{renderBody .BodyTemplate .}}.
	if _, err := t.ParseFS(tplFS, "templates/layout.html"); err != nil {
		panic("parse layout: " + err.Error())
	}

	return &Templates{t: t}
}

func (t *Templates) ExecuteTemplate(w io.Writer, name string, data any) error {
	return t.t.ExecuteTemplate(w, name, data)
}
