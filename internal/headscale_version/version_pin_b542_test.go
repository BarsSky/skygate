// version_pin_b542_test.go — B542 (2026-11-29)
//
// «сделать наконец авто выставление версии headscale».
//
// The declaration was the last manual number: `SKYGATE_HEADSCALE_VERSION_PIN` lived in
// `.env`, which docker freezes at container CREATION (so changing it needed
// `--force-recreate`), and when a probe could not answer the page fell back to «не задана»
// even though it had a perfectly good last-known version a minute earlier.
package headscale_version

import "testing"

func TestB542_ResolveDeclaredPinOrder(t *testing.T) {
	cases := []struct {
		name         string
		env, stored  string
		storedSource string
		wantValue    string
		wantSource   VersionPinSource
	}{
		{"env wins over everything", "0.29.7", "0.29.3", "auto", "0.29.7", PinSourceEnv},
		{"stored manual is respected", "", "0.29.7", "manual", "0.29.7", PinSourceManual},
		{"stored auto is the panel's own", "", "0.29.6", "auto", "0.29.6", PinSourceAuto},
		{"unknown source is treated as auto", "", "0.29.6", "something", "0.29.6", PinSourceAuto},
		{"nothing at all", "", "", "", "", PinSourceNone},
		{"env with whitespace is still env", "  0.29.7  ", "", "", "0.29.7", PinSourceEnv},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotValue, gotSource := ResolveDeclaredPin(c.env, c.stored, c.storedSource)
			if gotValue != c.wantValue || gotSource != c.wantSource {
				t.Fatalf("ResolveDeclaredPin(%q,%q,%q) = (%q,%q), want (%q,%q)",
					c.env, c.stored, c.storedSource, gotValue, gotSource, c.wantValue, c.wantSource)
			}
		})
	}
}

// TestB542_AutoNeverOverwritesTheOperator is the safety property: a number the operator
// typed (env, or a stored manual pin) must never be replaced by a detected one.
func TestB542_AutoNeverOverwritesTheOperator(t *testing.T) {
	for _, src := range []VersionPinSource{PinSourceEnv, PinSourceManual} {
		if AutoPinnable(src) {
			t.Errorf("AutoPinnable(%q) = true — the panel would overwrite the operator's value", src)
		}
	}
	for _, src := range []VersionPinSource{PinSourceAuto, PinSourceNone} {
		if !AutoPinnable(src) {
			t.Errorf("AutoPinnable(%q) = false — the panel would never fill the declaration", src)
		}
	}
}
