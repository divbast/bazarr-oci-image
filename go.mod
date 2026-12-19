// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

module github.com/divbast/bazarr-oci-image

go 1.27.4

require (
	// The tests read python/sources.toml and uv.lock with it; the standard
	// library has no TOML reader. It is the reader divbast/ci uses, at the
	// same version. Only the tests import it, never the image's command.
	github.com/BurntSushi/toml v1.6.0
	github.com/divbast/ci v0.0.0-00010101000000-000000000000
	go.yaml.in/yaml/v4 v4.0.0
)

// The harness and the contract suite, from the checkout of divbast/ci that
// just setup makes at the commit the workflows pin
replace github.com/divbast/ci => ./.ci
