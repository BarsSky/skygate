// headscale_version_pin_b542.go — B542 (2026-11-29)
//
// Page-side half of «авто выставление версии headscale»: the boot path writes the AUTO
// declaration once, but a skygate that runs for weeks would never refresh it after a
// headscale upgrade. The card already measures the running version on every render, so
// the same render keeps the stored declaration truthful — and says WHERE it came from.
package admin

import (
	"log"

	"skygate/internal/db"
	"skygate/internal/headscale_version"
)

// versionPinState is what the page shows next to the declared version.
type versionPinState struct {
	Declared string
	Source   headscale_version.VersionPinSource
}

// resolveVersionPin reads the stored declaration, applies the pure resolution rule and
// refreshes the AUTO value when the operator has not spoken.
//
// The write is deliberately quiet: it happens on a page render (an operator IS looking)
// and only when the value actually changes, so it cannot fill the audit table. The
// operator's own values (env, or a stored manual pin) are never overwritten.
func (s *Service) resolveVersionPin(envPin, detected string) versionPinState {
	stored, storedSrc := s.readVersionPinSettings()
	declared, source := headscale_version.ResolveDeclaredPin(envPin, stored, storedSrc)
	if detected == "" || !headscale_version.AutoPinnable(source) || detected == stored {
		return versionPinState{Declared: declared, Source: source}
	}
	if err := db.SetGlobalSetting(s.dbc(), headscale_version.VersionPinSettingKey, detected); err != nil {
		log.Printf("headscale-version: store auto pin %q: %v", detected, err)
		return versionPinState{Declared: declared, Source: source}
	}
	if err := db.SetGlobalSetting(s.dbc(), headscale_version.VersionPinSourceSettingKey,
		string(headscale_version.PinSourceAuto)); err != nil {
		log.Printf("headscale-version: store auto pin source: %v", err)
	}
	return versionPinState{Declared: detected, Source: headscale_version.PinSourceAuto}
}

// readVersionPinSettings is the two-key read (values are DATA, never paths).
func (s *Service) readVersionPinSettings() (pin, source string) {
	if s.dbc() == nil {
		return "", ""
	}
	pin, err := db.GetGlobalSetting(s.dbc(), headscale_version.VersionPinSettingKey, "")
	if err != nil {
		log.Printf("headscale-version: read stored pin: %v", err)
	}
	source, err = db.GetGlobalSetting(s.dbc(), headscale_version.VersionPinSourceSettingKey, "")
	if err != nil {
		log.Printf("headscale-version: read stored pin source: %v", err)
	}
	return pin, source
}
