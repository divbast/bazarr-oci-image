// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// The acceptance suite, which imports divbast/ci's harness and contract
// suite, in a module of its own, so that the root module, the image's own
// Go code, takes only the package supervise from divbast/ci.
module github.com/divbast/bazarr-oci-image/test

go 1.27.4

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/divbast/bazarr-oci-image v0.0.0-00010101000000-000000000000
	github.com/divbast/ci v0.0.0-00010101000000-000000000000
	go.yaml.in/yaml/v4 v4.0.0
)

// The root module, whose program package names the stop bound the suite
// holds PID 1 to. go mod tidy reads its go.mod through this, so it raises
// each module both require to at least the root's version
replace github.com/divbast/bazarr-oci-image => ../

// The harness and the contract suite, from the checkout of divbast/ci that
// just setup makes at the commit the workflows pin
replace github.com/divbast/ci => ../.ci
