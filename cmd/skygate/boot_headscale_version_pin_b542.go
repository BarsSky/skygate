// boot_headscale_version_pin_b542.go — B542 (2026-11-29).
//
// The headscale version DECLARATION moved from a `.env`-only value into the database,
// with a source (env / manual / auto). This file is the boot-side half: read the stored
// declaration, and write the AUTO one when the panel detects a version and the operator
// has not spoken.
//
// WHY the database. On a docker install `.env` is frozen at container CREATION, so
// changing the pin meant `--force-recreate` (the same trap B296 removed for the probe
// host). A global setting takes effect on the next boot — or on the next render, which
// is what the page does.
package main

import (
	"log"

	"skygate/internal/db"
	"skygate/internal/headscale_version"
)

// headscaleVersionPinFromDB returns the stored declaration and its source ("" when
// unset). A read failure is not fatal: the declaration simply falls back to the env.
func (b bootCtx) headscaleVersionPinFromDB() (pin, source string) {
	if b.db == nil {
		return "", ""
	}
	pin, err := db.GetGlobalSetting(b.db.DB, headscale_version.VersionPinSettingKey, "")
	if err != nil {
		log.Printf("headscale-version: read stored pin: %v", err)
		return "", ""
	}
	src, err := db.GetGlobalSetting(b.db.DB, headscale_version.VersionPinSourceSettingKey, "")
	if err != nil {
		log.Printf("headscale-version: read stored pin source: %v", err)
		return pin, ""
	}
	return pin, src
}

// persistAutoVersionPin writes the AUTO declaration for a detected version and returns
// the declaration the monitor should use. It NEVER overwrites the operator's word:
// when the source is env or manual, the detected value is ignored for the DECLARATION
// (it still wins every comparison, per B297).
func (b bootCtx) persistAutoVersionPin(detected, declared string, source headscale_version.VersionPinSource) string {
	if detected == "" || !headscale_version.AutoPinnable(source) {
		return declared
	}
	if detected == declared {
		return declared
	}
	if b.db == nil {
		return declared
	}
	if err := db.SetGlobalSetting(b.db.DB, headscale_version.VersionPinSettingKey, detected); err != nil {
		log.Printf("headscale-version: store detected version %q: %v", detected, err)
		return declared
	}
	if err := db.SetGlobalSetting(b.db.DB, headscale_version.VersionPinSourceSettingKey, string(headscale_version.PinSourceAuto)); err != nil {
		log.Printf("headscale-version: store pin source: %v", err)
	}
	log.Printf("headscale-version: AUTO declaration set to %q (was %q, source %s) — no .env edit needed; the detected version still wins every comparison",
		detected, declared, source)
	return detected
}
