// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/divbast/ci/harness"
)

// numericHostname is a container hostname, the start of a container's ID
// as Docker and Podman give it, that reads as a TOML float: 92976 times
// ten to the 276595th, inf. About one such hostname in 160 reads as a TOML
// integer or float.
const numericHostname = "92976e276595"

// serveNamed serves Bazarr from image under the contract, on vol, with
// hostname as the container's, once the shipped probe passes, and returns
// it with the API key Bazarr made, which r hides from then on.
func serveNamed(r *redactor, e harness.Engine, image string, vol harness.Mount, hostname string) (s *harness.Serving, key string) {
	r.Helper()
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
	spec.Extra = append(spec.Extra, "--hostname", hostname)
	s, err := e.Serve(r.Context(), r, &harness.ServeSpec{Run: spec, AppPort: appPort, ReadyPath: pingPath})
	if err != nil {
		r.Fatalf("serving %s: %v", image, err)
	}
	if err = waitHealthy(r.Context(), s.C); err != nil {
		r.Fatalf("Bazarr never became healthy: %v", err)
	}
	if key, err = apiKey(r.Context(), s.C); err != nil {
		r.Fatal(err)
	}
	hideKey(r, key)
	return s, key
}

// storedHostname returns general.hostname as config.yaml in s holds it,
// and the YAML type it has there.
func storedHostname(tb testing.TB, s *harness.Serving) (value any, kind string) {
	tb.Helper()
	text, err := inPython(tb.Context(), s.C, "", readFileCode, configYAML)
	if err != nil {
		tb.Fatal(err)
	}
	var got struct {
		General struct {
			Hostname any `yaml:"hostname"`
		} `yaml:"general"`
	}
	if err = yaml.Unmarshal([]byte(text), &got); err != nil {
		tb.Fatalf("reading %s: %v", configYAML, err)
	}
	return got.General.Hostname, fmt.Sprintf("%T", got.General.Hostname)
}

// savesWithHostname saves form through Bazarr's settings API, as the UI's
// Save does, and checks Bazarr takes it, 204, and that config.yaml then
// stores general.hostname as the string want.
func savesWithHostname(tb *redactor, s *harness.Serving, key, when string, form url.Values, want string) {
	tb.Helper()
	resp, err := postAPI(tb, s, key, "/api/system/settings", form)
	harness.Answers(tb, when+": saving a setting through the settings API answers 204", http.StatusNoContent, resp, err)
	value, kind := storedHostname(tb, s)
	harness.Equal(harness.NewChecks(tb), when+": config.yaml stores general.hostname as the string "+want,
		"string "+want, fmt.Sprintf("%s %v", kind, value))
}

// parserSetting is one setting the hostname tests save, as Settings >
// Subtitles saves it, which leaves the hostname as it was.
var parserSetting = url.Values{"settings-general-embedded_subtitles_parser": {"ffprobe"}}

// TestHostnameStaysString checks that Bazarr keeps its general.hostname
// setting a string, whatever the host's name reads as: on a first start
// of a container named numericHostname, and after its restart; on a start
// whose config.yaml already holds hostname: .inf, which is repaired to the
// container's hostname, the default the number came from; and for a
// digits-only hostname saved through the settings API, before and after
// a restart. Each save answers 204, and config.yaml stores the hostname as
// a string. build/patches/config-hostname.patch sets it back to a string
// after each validation's TOML parsing of the defaults, and has the
// settings API keep it one. Without it, a container named numericHostname
// got hostname: .inf in config.yaml at its first start, and Bazarr refused
// every settings save after it, 406, start after start.
func TestHostnameStaysString(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)

	t.Run("a first start", func(t *testing.T) {
		t.Parallel()
		tb := redacting(t)
		s, key := serveNamed(tb, e, image, configVolume(tb, e), numericHostname)
		savesWithHostname(tb, s, key, "the first start", parserSetting, numericHostname)
		if err := s.Restart(tb.Context()); err != nil {
			tb.Fatal(err)
		}
		if err := waitHealthy(tb.Context(), s.C); err != nil {
			tb.Fatalf("Bazarr never became healthy again: %v", err)
		}
		savesWithHostname(tb, s, key, "after a restart", parserSetting, numericHostname)
	})

	t.Run("a config.yaml holding .inf", func(t *testing.T) {
		t.Parallel()
		tb := redacting(t)
		vol := carryOver(tb, e, image, "general:\n  ip: '*'\n  hostname: .inf\n")
		s, key := serveNamed(tb, e, image, vol, numericHostname)
		savesWithHostname(tb, s, key, "the next start, repaired to the container's hostname", parserSetting, numericHostname)
	})

	t.Run("a digits-only hostname saved through the API", func(t *testing.T) {
		t.Parallel()
		tb := redacting(t)
		s, key := serveNamed(tb, e, image, configVolume(tb, e), "bazarr-hostname-test")
		savesWithHostname(tb, s, key, "the save", url.Values{"settings-general-hostname": {"123456789012"}}, "123456789012")
		savesWithHostname(tb, s, key, "a save after it", parserSetting, "123456789012")
		if err := s.Restart(tb.Context()); err != nil {
			tb.Fatal(err)
		}
		if err := waitHealthy(tb.Context(), s.C); err != nil {
			tb.Fatalf("Bazarr never became healthy again: %v", err)
		}
		savesWithHostname(tb, s, key, "a save after a restart", parserSetting, "123456789012")
	})
}
