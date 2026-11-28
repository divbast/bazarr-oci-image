// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package bazarrconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// configDir is a Bazarr config folder whose config/config.yaml holds
// text.
func configDir(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "config.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestBaseURLForms: every way of spelling a base URL that Bazarr starts
// with comes out as "" or /x, with no trailing slash and no doubled one,
// where Bazarr serves it, for health to put before /api.
func TestBaseURLForms(t *testing.T) {
	t.Setenv("BAZARR_CONFIG_BASE_FILE_PATH", "")
	for _, tt := range []struct{ value, want string }{ //nolint:paralleltest // t.Setenv above: no subtest may run in parallel
		{"''", ""},
		{"/", ""},
		{"/bazarr", "/bazarr"},
		{"//bazarr//", "/bazarr"},
		{"/a//b/", "/a/b"},
		{"/bazarr/", "/bazarr"},
		{`"/a b"`, "/a b"},
	} {
		t.Run(tt.value, func(t *testing.T) {
			got, err := BaseURL(configDir(t, "general:\n  base_url: "+tt.value+"\n"))
			if err != nil || got != tt.want {
				t.Errorf("BaseURL() with base_url: %s = %q, %v; want %q, nil", tt.value, got, err, tt.want)
			}
		})
	}
}

// TestBaseURLWithoutSlash: a base URL that does not begin with /, which
// Bazarr stops on at its start, is an error that names the file, the
// value, and the value to set instead, never a URL to ping.
func TestBaseURLWithoutSlash(t *testing.T) {
	t.Setenv("BAZARR_CONFIG_BASE_FILE_PATH", "")
	for _, tt := range []struct{ value, quoted, fix string }{ //nolint:paralleltest // t.Setenv above: no subtest may run in parallel
		{"bazarr", `"bazarr"`, "/bazarr"},
		{"bazarr/", `"bazarr/"`, "/bazarr"},
		{"a/b", `"a/b"`, "/a/b"},
	} {
		t.Run(tt.value, func(t *testing.T) {
			dir := configDir(t, "general:\n  base_url: "+tt.value+"\n")
			want := filepath.Join(dir, "config", "config.yaml") + ": general.base_url is " + tt.quoted +
				", and Bazarr stops at its start on a base URL that does not begin with /. Set it to " + tt.fix +
				", and restart the container"
			if got, err := BaseURL(dir); err == nil || err.Error() != want {
				t.Errorf("BaseURL() with base_url: %s = %q, %v; want the error %q", tt.value, got, err, want)
			}
		})
	}
}

// TestHealthConfig: a config.yaml that is absent, or names no base URL,
// gives Bazarr's default, none; one that is not YAML is an error that
// names the file.
func TestHealthConfig(t *testing.T) {
	t.Setenv("BAZARR_CONFIG_BASE_FILE_PATH", "")

	if got, err := BaseURL(t.TempDir()); got != "" || err != nil {
		t.Errorf("BaseURL() with no config.yaml = %q, %v; want \"\", nil", got, err)
	}
	if got, err := BaseURL(configDir(t, "general: [\n")); err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Errorf("BaseURL() with broken YAML = %q, %v; want an error naming config.yaml", got, err)
	}
	if got, err := BaseURL(configDir(t, "auth:\n  type: form\n")); got != "" || err != nil {
		t.Errorf("BaseURL() with no general section = %q, %v; want \"\", nil", got, err)
	}
	// Settings of the wrong shape: one plain line naming the file and the
	// key, never Go's types
	for _, tt := range []struct{ text, want string }{
		{"general: foo\n", "general is not a mapping"},
		{"general:\n  base_url: [a]\n", "general.base_url is not text"},
		{"general:\n  base_url: {a: b}\n", "general.base_url is not text"},
		{"general:\n  base_url: 5\n", "general.base_url is not text"},
		{"- general\n", "the file is not a mapping of settings"},
	} {
		dir := configDir(t, tt.text)
		want := filepath.Join(dir, "config", "config.yaml") + ": " + tt.want
		if got, err := BaseURL(dir); err == nil || err.Error() != want {
			t.Errorf("BaseURL() with %q = %q, %v; want the error %q", tt.text, got, err, want)
		}
	}
	// No value is Bazarr's default, none
	if got, err := BaseURL(configDir(t, "general:\n  base_url:\n")); got != "" || err != nil {
		t.Errorf("BaseURL() with an empty base_url = %q, %v; want \"\", nil", got, err)
	}
	if got, err := BaseURL(configDir(t, "general:\n")); got != "" || err != nil {
		t.Errorf("BaseURL() with an empty general = %q, %v; want \"\", nil", got, err)
	}
	if got, err := BaseURL(configDir(t, "")); got != "" || err != nil {
		t.Errorf("BaseURL() with an empty config.yaml, as Bazarr first writes it = %q, %v; want \"\", nil", got, err)
	}

	// BAZARR_CONFIG_BASE_FILE_PATH moves the file's folder, as it does
	// Bazarr's
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "config.yaml"), []byte("general:\n  base_url: /moved/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BAZARR_CONFIG_BASE_FILE_PATH", elsewhere)
	if got, err := BaseURL(configDir(t, "general:\n  base_url: /not-here\n")); got != "/moved" || err != nil {
		t.Errorf("BaseURL() with BAZARR_CONFIG_BASE_FILE_PATH set = %q, %v; want \"/moved\", nil", got, err)
	}
}
