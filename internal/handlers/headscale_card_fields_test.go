package handlers

// headscale_card_fields_test.go — B539 (2026-11-29): the operator's /admin/headscale page rendered
// as a bare error string:
//
//	render: template: layout.html:370:2: executing "layout" at <error calling renderBody>:
//	template: headscale.html:118:7: executing "body-admin-headscale" at <.PostRestartText>:
//	can't evaluate field PostRestartText in type admin.headscaleServiceView
//
// The card is `{{with .Service}}`, so from line 21 the template's `.` is the SERVICE VIEW, while
// `PostRestartText` was a PAGE-DATA key: the lookup asked the struct for a field it does not have,
// and Go's template engine turns that into a runtime error that BLANKS THE WHOLE PAGE.
//
// WHY NOTHING CAUGHT IT: every check on this page is static (grep, table-wrap), and the render
// tests that exist never execute the card. This test closes the class instead of the instance: it
// parses the real struct with go/ast, reads the real template, and asserts that every field the
// card reads WITH A BARE DOT exists on the view — and that none of them is a page-data key reachable
// only from the map (which is exactly the defect). It also proves its own detector on a planted
// violation, because a scanner that silently matches nothing reports success forever.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// b539ScanFields returns the fields referenced with a bare dot at the WITH-BLOCK's own level.
// A nested {{with}} or {{range}} rebinds `.`, so refs inside one belong to another type and are
// not this card's business; {{if}}/{{else}} do NOT rebind, which is why the depth counts only the
// two rebinding actions.
func b539ScanFields(block string) []string {
	var refs []string
	depth := 0
	rest := block
	for {
		open := strings.Index(rest, "{{")
		if open < 0 {
			// trailing literal text still belongs to the deepest open context
			if depth == 1 {
				refs = append(refs, b539FieldsIn(rest)...)
			}
			break
		}
		if depth == 1 {
			refs = append(refs, b539FieldsIn(rest[:open])...)
		}
		closeIdx := strings.Index(rest[open:], "}}")
		if closeIdx < 0 {
			break
		}
		action := strings.TrimSpace(strings.Trim(strings.TrimSpace(rest[open+2:open+closeIdx]), "-"))
		rest = rest[open+closeIdx+2:]
		switch {
		case strings.HasPrefix(action, "with "), strings.HasPrefix(action, "range "):
			// the REBINDING action's own argument is evaluated in the OUTER context
			if depth == 1 {
				refs = append(refs, b539FieldsIn(action)...)
			}
			depth++
		case strings.HasPrefix(action, "end"):
			depth--
		default:
			if depth == 1 {
				refs = append(refs, b539FieldsIn(action)...)
			}
		}
		if depth < 0 {
			depth = 0
		}
	}
	return refs
}

// b539FieldsIn extracts `.Name` / `.Name.Field` roots, ignoring `$.Name` (page root by design).
func b539FieldsIn(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] != '.' {
			continue
		}
		if i > 0 && (s[i-1] == '$' || s[i-1] == '.' || s[i-1] == '_' ||
			(s[i-1] >= 'a' && s[i-1] <= 'z') || (s[i-1] >= 'A' && s[i-1] <= 'Z') ||
			(s[i-1] >= '0' && s[i-1] <= '9')) {
			continue
		}
		j := i + 1
		for j < len(s) && (s[j] == '_' || (s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9')) {
			j++
		}
		if j > i+1 {
			name := s[i+1 : j]
			if name[0] >= 'A' && name[0] <= 'Z' {
				out = append(out, name)
			}
		}
	}
	return out
}

// b539WithBlock returns the text of `{{with .Service}} … {{end}}` (the outermost match), by brace
// counting over `{{` actions.
func b539WithBlock(tpl string) (string, bool) {
	start := strings.Index(tpl, "{{with .Service}}")
	if start < 0 {
		return "", false
	}
	depth := 0
	i := start
	for i < len(tpl) {
		open := strings.Index(tpl[i:], "{{")
		if open < 0 {
			return "", false
		}
		open += i
		closeIdx := strings.Index(tpl[open:], "}}")
		if closeIdx < 0 {
			return "", false
		}
		action := strings.TrimSpace(tpl[open+2 : open+closeIdx])
		if strings.HasPrefix(action, "with ") || strings.HasPrefix(action, "range ") ||
			strings.HasPrefix(action, "define ") {
			depth++
		} else if strings.HasPrefix(action, "end") {
			depth--
			if depth == 0 {
				return tpl[start : open+closeIdx+2], true
			}
		}
		i = open + closeIdx + 2
	}
	return "", false
}

// b539ViewFields parses the real admin source and returns the struct's field names.
func b539ViewFields(t *testing.T) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "../feature/admin/headscale.go", nil, 0)
	if err != nil {
		t.Fatalf("B539: parse internal/feature/admin/headscale.go: %v", err)
	}
	fields := map[string]bool{}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "headscaleServiceView" {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		found = true
		for _, f := range st.Fields.List {
			for _, name := range f.Names {
				fields[name.Name] = true
			}
		}
		return false
	})
	if !found {
		t.Fatal("B539: headscaleServiceView not found in the admin source")
	}
	return fields
}

// TestB539_HeadscaleCardReadsOnlyViewFields is the guard for the live crash.
func TestB539_HeadscaleCardReadsOnlyViewFields(t *testing.T) {
	raw, err := templatesFS.ReadFile("templates/admin/headscale.html")
	if err != nil {
		t.Fatalf("B539: read the headscale template: %v", err)
	}
	block, ok := b539WithBlock(string(raw))
	if !ok {
		t.Fatal("B539: the `{{with .Service}}` card was not found — has the page been restructured?")
	}
	fields := b539ViewFields(t)
	var missing []string
	for _, name := range b539ScanFields(block) {
		if !fields[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("B539: the service card reads %v with a bare dot, but headscaleServiceView has no such field(s) — the page would render as an error string.\nView fields: %v", missing, fields)
	}
}

// TestB539_DetectorSeesAPlantedViolation proves the scanner above is not toothless: a card that
// reads a page-data key (the live defect, verbatim) must be reported, and a `$.` reference must NOT
// be. A check that matches nothing passes forever.
func TestB539_DetectorSeesAPlantedViolation(t *testing.T) {
	planted := `{{with .Service}}<p>{{.StateKey}}</p>{{if .PostRestartText}}x{{end}}{{$.FlashSuccess}}{{end}}`[:0]
	planted = "{{with .Service}}{{.StateKey}}{{if .PostRestartText}}x{{end}}{{$.FlashSuccess}}{{end}}"
	block, ok := b539WithBlock(planted)
	if !ok {
		t.Fatal("B539: the planted card was not extracted")
	}
	got := b539ScanFields(block)
	seen := map[string]bool{}
	for _, n := range got {
		seen[n] = true
	}
	if !seen["PostRestartText"] {
		t.Fatalf("B539: the detector did NOT see the planted `.PostRestartText` (scanned %v)", got)
	}
	if seen["FlashSuccess"] {
		t.Fatalf("B539: `$.FlashSuccess` must not be reported as a bare-dot field (scanned %v)", got)
	}
	if !seen["StateKey"] {
		t.Fatalf("B539: the detector missed a legitimate view field (scanned %v)", got)
	}
}
