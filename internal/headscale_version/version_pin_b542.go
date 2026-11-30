// version_pin_b542.go — B542 (2026-11-29)
//
// «сделать авто выставление версии headscale».
//
// The DECLARATION (SKYGATE_HEADSCALE_VERSION_PIN) was the one manual number left on
// the page: the detected version is already measured (API → root endpoint → CLI,
// B297) and already wins the comparison, but it lived only in the process, so
//
//   - after a restart, and whenever detection cannot run (daemon down, no CLI in the
//     container, API error) the page fell back to «не задана»;
//   - on a docker install fixing that meant editing `.env`, which docker freezes at
//     container CREATION — i.e. `--force-recreate`, the same trap B296 removed for
//     the probe host.
//
// So the declaration gets a home in the database and a SOURCE, resolved in a fixed
// order:
//
//	env     — SKYGATE_HEADSCALE_VERSION_PIN, the operator's explicit word. Wins.
//	manual  — a value the operator pinned from the page later (reserved for B543).
//	auto    — the LAST version the daemon answered, written by the panel itself.
//
// The auto value is a fallback, never an override: detection still wins every
// comparison (B297). What it buys is that the page stops saying «не задана» and
// keeps a truthful last-known version when the probe cannot answer.
package headscale_version

import "strings"

// VersionPinSource says where the declaration came from.
type VersionPinSource string

const (
	// PinSourceEnv — SKYGATE_HEADSCALE_VERSION_PIN is set; the operator decides.
	PinSourceEnv VersionPinSource = "env"
	// PinSourceManual — a value pinned from the panel (stored, not env).
	PinSourceManual VersionPinSource = "manual"
	// PinSourceAuto — the panel wrote the last detected version itself.
	PinSourceAuto VersionPinSource = "auto"
	// PinSourceNone — nothing declared and nothing detected yet.
	PinSourceNone VersionPinSource = "none"
)

// Global-setting keys (both are DATA, never paths).
const (
	VersionPinSettingKey       = "headscale.version_pin"
	VersionPinSourceSettingKey = "headscale.version_pin_source"
)

// ResolveDeclaredPin is the pure resolution rule.
//
//	env non-empty                       → (env, env)
//	stored non-empty and source manual  → (stored, manual)
//	stored non-empty                    → (stored, auto)
//	otherwise                           → ("", none)
//
// An unknown/foreign source value is treated as auto: a stored number the operator
// did not pin is a fallback, and saying so is better than presenting it as a
// deliberate declaration.
func ResolveDeclaredPin(envPin, storedPin, storedSource string) (string, VersionPinSource) {
	if v := strings.TrimSpace(envPin); v != "" {
		return v, PinSourceEnv
	}
	stored := strings.TrimSpace(storedPin)
	if stored == "" {
		return "", PinSourceNone
	}
	if VersionPinSource(strings.TrimSpace(storedSource)) == PinSourceManual {
		return stored, PinSourceManual
	}
	return stored, PinSourceAuto
}

// AutoPinnable reports whether the panel may overwrite the stored declaration with
// the detected version. It must not when the operator's word is in play (env or a
// manual pin) — an automatic write over a deliberate value is the kind of
// «helpfulness» that loses an operator's setting.
func AutoPinnable(source VersionPinSource) bool {
	return source == PinSourceAuto || source == PinSourceNone
}
