package handlers

// exit_rules_preferred_cell_b529_test.go — B529 step 2: the preferred badge is ONE definition.
//
// WHY THIS TEST EXISTS: the five copies of the cell had DIVERGED. Three handled
// `served_by_owner` (the B439 case: the assignment table serves the rule, the traffic flows, only
// the relay differs from the one the rule names) and two — the ungrouped tail and the grouped
// fan-out table — did not, so those tables painted a working rule red as `wrong`. Extracting the
// cell therefore also FIXED that, and the fix must be pinned by rendering, not by grepping: the
// property is "the badge renders an info chip for served_by_owner", which only execution shows.

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
	"testing"
)

// b529RenderCell renders the real partial with one dict, using the same funcmap the helper uses.
func b529RenderCell(t *testing.T, kv ...any) string {
	t.Helper()
	partial, err := templatesFS.ReadFile("templates/exit_rules_partials.html")
	if err != nil {
		t.Fatalf("read the partial: %v", err)
	}
	tpl := template.New("cell").Funcs(template.FuncMap{
		"t":  func(key string) string { return key },
		"tf": func(key string, args ...any) string { return fmt.Sprintf("%s%v", key, args) },
		"dict": func(pairs ...any) (map[string]any, error) {
			if len(pairs)%2 != 0 {
				return nil, fmt.Errorf("odd args")
			}
			m := map[string]any{}
			for i := 0; i < len(pairs); i += 2 {
				m[pairs[i].(string)] = pairs[i+1]
			}
			return m, nil
		},
	})
	if _, err := tpl.Parse(string(partial)); err != nil {
		t.Fatalf("parse the partial: %v", err)
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "rule-preferred-cell", map[string]any(
		b529PairsToMap(kv))); err != nil {
		t.Fatalf("render the cell: %v", err)
	}
	return buf.String()
}

// b529PairsToMap turns the flat dict argument list into the map the partial reads.
func b529PairsToMap(kv []any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// b529Row is the shape the partial reads through .Row.
type b529Row struct {
	ID          int64
	TargetValue string
}

// b529Self is the page root the partial reads through .Self.
type b529Self struct {
	StatusByRuleID map[int64]string
	ServedByRuleID map[int64]string
	DeviceInfos    []any
}

func b529SelfFor(ruleID int64, status, servedBy string) b529Self {
	return b529Self{
		StatusByRuleID: map[int64]string{ruleID: status},
		ServedByRuleID: map[int64]string{ruleID: servedBy},
	}
}

// TestB529_PreferredCellKnowsServedByOwner is the fix itself: the ONE definition renders the
// B439 state as information (not as the red "wrong" chip), in every table that calls it.
func TestB529_PreferredCellKnowsServedByOwner(t *testing.T) {
	out := b529RenderCell(t,
		"Row", b529Row{ID: 7, TargetValue: "youtube.com"},
		"Self", b529SelfFor(7, "served_by_owner", "emilia"),
		"HasRelay", true,
		"ExitNode", "karolina",
	)
	if !strings.Contains(out, "fa-right-left") {
		t.Fatalf("served_by_owner must render the right-left chip, got:\n%s", out)
	}
	if strings.Contains(out, "fa-triangle-exclamation") {
		t.Fatalf("served_by_owner must NOT render the red mismatch chip — that is the defect this partial removes:\n%s", out)
	}
	if !strings.Contains(out, "exit_rules.served_by_owner") {
		t.Fatalf("the served-by-owner text is missing:\n%s", out)
	}
}

// TestB529_PreferredCellKeepsEveryState pins the rest: the extraction was supposed to change ONE
// behaviour, so a state that used to have its own chip must still have it.
func TestB529_PreferredCellKeepsEveryState(t *testing.T) {
	cases := []struct{ status, want, wantNot string }{
		{"approved", "fa-check", "fa-triangle-exclamation"},
		{"auto_pending", "fa-arrows-rotate", "fa-triangle-exclamation"},
		{"pending", "fa-clock", "fa-triangle-exclamation"},
		{"wrong", "fa-triangle-exclamation", "fa-right-left"},
		{"", "fa-question", "fa-triangle-exclamation"},
	}
	for _, c := range cases {
		out := b529RenderCell(t,
			"Row", b529Row{ID: 9, TargetValue: "x.example"},
			"Self", b529SelfFor(9, c.status, ""),
			"HasRelay", true,
			"ExitNode", "karolina",
			"Pref", "emilia",
		)
		if !strings.Contains(out, c.want) {
			t.Fatalf("status %q lost its %s chip:\n%s", c.status, c.want, out)
		}
		if !strings.Contains(out, "tag") {
			t.Fatalf("status %q rendered no chip at all:\n%s", c.status, out)
		}
	}
}

// TestB529_NoInlinePreferredCellIsLeft: the page must CALL the partial, not carry a copy.
func TestB529_NoInlinePreferredCellIsLeft(t *testing.T) {
	page, err := templatesFS.ReadFile("templates/exit_rules.html")
	if err != nil {
		t.Fatalf("read the page: %v", err)
	}
	if strings.Contains(string(page), `<td class="col-preferred">`) {
		t.Fatal("the user page still carries an inline preferred cell — the partial is the definition")
	}
	if got := strings.Count(string(page), `{{template "rule-preferred-cell"`); got != 5 {
		t.Fatalf("the user page calls the partial %d time(s), want 5", got)
	}
}
