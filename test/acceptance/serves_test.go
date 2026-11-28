// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/json"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// builtIndex is the web UI's page as the build leaves it, which Bazarr
// fills in with Jinja as it serves it.
const builtIndex = "/app/frontend/build/index.html"

// The two places Bazarr fills in builtIndex: the page's base, and the
// settings it hands the UI, as JSON in a template string.
var (
	baseTag  = regexp.MustCompile(`<base href="[^"]*" />`)
	injected = regexp.MustCompile("(?s)JSON\\.parse\\(`(.*?)`\\)")
)

// refs are the URLs a page's <script src> and <link href> name, in the
// order the page has them.
var refs = regexp.MustCompile(`(?is)<(?:script|link)\b[^>]*?\s(?:src|href)="([^"]+)"`)

// pageRefs returns the URLs page's scripts and links name.
func pageRefs(page string) []string {
	ms := refs.FindAllStringSubmatch(page, -1)
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m[1])
	}
	return out
}

// skeleton is page with the two places Bazarr fills in made alike, so
// that what is left is the build's own, less the newline at its end,
// which Jinja drops.
func skeleton(page string) string {
	page = baseTag.ReplaceAllString(page, `<base href="BASE" />`)
	return strings.TrimSpace(injected.ReplaceAllString(page, "JSON.parse(`SETTINGS`)"))
}

// TestUIServed is the web UI on a fresh install, from a client outside
// the container: / answers 200 with the page the build made, its base and
// its settings filled in, and nothing else changed; its settings say no
// base URL, and every script and stylesheet, icon and manifest it names
// answers 200 with a body. The page carries the API key until a login is
// set, so it is read first, and hidden.
func TestUIServed(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	s, _ := serveBazarr(tb, e, image, configVolume(tb, e))
	checks := harness.NewChecks(tb)

	resp, err := s.Get(tb.Context(), "/", nil)
	harness.Answers(tb, "GET / answers 200", http.StatusOK, resp, err)
	if err != nil || resp.Status != http.StatusOK {
		return
	}
	built, err := inPython(tb.Context(), s.C, "", readFileCode, builtIndex)
	if err != nil {
		tb.Fatalf("reading %s: %v", builtIndex, err)
	}
	page := string(resp.Body)
	checks.True("it is HTML", strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"), resp.Header.Get("Content-Type"))
	checks.True("it is the build's index.html, its base and settings filled in", skeleton(page) == skeleton(built),
		"the page as served differs from "+builtIndex+" beyond the two places Bazarr fills in")
	checks.True("its base is /", strings.Contains(page, `<base href="/" />`), harness.Clip(baseTag.FindString(page)))
	var settings struct {
		BaseURL *string `json:"baseUrl"`
	}
	m := injected.FindStringSubmatch(page)
	checks.True("it hands the UI its settings as JSON, with no base URL",
		len(m) == 2 && json.Unmarshal([]byte(m[1]), &settings) == nil && settings.BaseURL != nil && *settings.BaseURL == "", "")

	want := pageRefs(built)
	checks.True("the build's page names scripts and stylesheets", len(want) > 3, strings.Join(want, ", "))
	harness.Equal(checks, "the page names what the build's does", strings.Join(want, " "), strings.Join(pageRefs(page), " "))
	for _, ref := range slices.Compact(slices.Sorted(slices.Values(want))) {
		// Each is relative to the base, /
		p := path.Clean("/" + strings.TrimPrefix(ref, "./"))
		resp, err := s.Get(tb.Context(), p, nil)
		harness.Answers(tb, "GET "+p+", which the page names, answers 200", http.StatusOK, resp, err)
		if err == nil {
			checks.True(p+" has a body", len(resp.Body) > 0, "")
		}
	}
}
