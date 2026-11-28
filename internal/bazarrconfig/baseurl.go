// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package bazarrconfig reads what health needs from Bazarr's own
// settings file, config.yaml, which Bazarr alone writes.
package bazarrconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"
)

// baseFilePath is the environment variable that moves the folder holding
// config.yaml, as Bazarr reads it: <config>/config when it is unset.
const baseFilePath = "BAZARR_CONFIG_BASE_FILE_PATH"

// BaseURL returns the base URL Bazarr serves under, general.base_url in
// <configDir>/config/config.yaml, or in config.yaml in the folder
// BAZARR_CONFIG_BASE_FILE_PATH names when that is set and not empty. It
// is "" or a path of the form /x, with no slash at its end, as Bazarr
// puts it before /api; "" also when the file, its general section or the
// setting is absent, as before Bazarr's first start. A file that is not
// YAML, or whose general or base_url is of the wrong kind, is an error
// naming the file, and the setting.
func BaseURL(configDir string) (string, error) {
	dir := os.Getenv(baseFilePath)
	if dir == "" {
		dir = filepath.Join(configDir, "config")
	}
	path := filepath.Join(dir, "config.yaml")
	data, err := os.ReadFile(path) //nolint:gosec // G304: Bazarr's own settings file, where Bazarr reads it from
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	base, err := baseURL(data)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return normalise(base), nil
}

// baseURL is general.base_url in the YAML data, or "" where the file,
// the section or the setting holds nothing. Settings of the wrong shape
// are named in plain words, never in Go's types.
func baseURL(data []byte) (string, error) {
	var settings any
	if err := yaml.Unmarshal(data, &settings); err != nil {
		return "", err
	}
	if settings == nil {
		return "", nil
	}
	top, ok := settings.(map[string]any)
	if !ok {
		return "", errors.New("the file is not a mapping of settings")
	}
	if top["general"] == nil {
		return "", nil
	}
	general, ok := top["general"].(map[string]any)
	if !ok {
		return "", errors.New("general is not a mapping")
	}
	if general["base_url"] == nil {
		return "", nil
	}
	base, ok := general["base_url"].(string)
	if !ok {
		return "", errors.New("general.base_url is not text")
	}
	return base, nil
}

// normalise writes base as "" or /x with no slash at its end: Bazarr
// strips the slashes at the end itself, and a URL path starts with one.
func normalise(base string) string {
	base = strings.TrimRight(base, "/")
	if base != "" && !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	return base
}
