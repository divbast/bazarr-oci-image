// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package upstream checks, at lint time, what the Containerfile assumes of
// the Bazarr commit it pins: the Node major its frontend builds on, the
// newest Python its start-up check accepts, and the PostgreSQL driver
// that python/sources.toml's extra stands in for. Each file is read from
// GitHub at the pinned commit, which a commit hash fixes, so a bump of
// BAZARR_COMMIT changes the Containerfile, and the next lint run reads
// the new commit's files.
package upstream

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BurntSushi/toml"
)

// containerfile is the Containerfile, from this package's directory.
const containerfile = "../Containerfile"

// sourcesTOML is what divbast/ci's divbast-pins resolves the image's
// Python packages from, whose extra names psycopg2 for upstream's
// psycopg2-binary.
const sourcesTOML = "../python/sources.toml"

// tryWithin bounds each try at a file.
const tryWithin = 20 * time.Second

var (
	commitARG  = regexp.MustCompile(`(?m)^ARG BAZARR_COMMIT=([0-9a-f]{40})$`)
	nodeFROM   = regexp.MustCompile(`(?m)^FROM dhi\.io/node:(\d+)\.[0-9.]+-debian13-dev@sha256:[0-9a-f]{64} AS frontend$`)
	pythonARG  = regexp.MustCompile(`(?m)^ARG RUNTIME_IMAGE=dhi\.io/python:3\.(\d+)\.\d+-debian13@sha256:[0-9a-f]{64}$`)
	nvmrcMajor = regexp.MustCompile(`^v?(\d+)\.\d+\.\d+$`)
	pyLimit    = regexp.MustCompile(`int\(python_version\[1\]\) > (\d+):`)
)

// read returns the Containerfile's text.
func read(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile(containerfile)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

// capture returns the one group re matches in text, which source names,
// or fails the test.
func capture(t *testing.T, re *regexp.Regexp, source, text, what string) string {
	t.Helper()

	m := re.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("%s has no %s matching %s", source, what, re)
	}

	return m[1]
}

// upstreamFile returns path as Bazarr has it at the commit the Containerfile
// pins.
func upstreamFile(t *testing.T, path string) string {
	t.Helper()

	commit := capture(t, commitARG, "the Containerfile", read(t), "ARG BAZARR_COMMIT")

	body, err := fetch(t.Context(), http.DefaultClient, commit, path, os.Getenv("GITHUB_TOKEN"))
	if err != nil {
		t.Fatal(err)
	}

	return body
}

// fetch returns path as Bazarr has it at commit, from GitHub's raw file
// service, with three tries, and when each finds no answer, a 429 or a
// 5xx, from GitHub's API, which serves the same file, with token. Any
// other failure is final.
func fetch(ctx context.Context, client *http.Client, commit, path, token string) (string, error) {
	var raw error

	for try := range 3 {
		time.Sleep(time.Duration(try) * 5 * time.Second)

		body, again, err := get(ctx, client, "https://raw.githubusercontent.com/morpheus65535/bazarr/"+commit+"/"+path, nil)
		if !again {
			return body, err
		}

		raw = err
	}

	if token == "" {
		return "", fmt.Errorf("%w; and GitHub's API was not asked for it, since GITHUB_TOKEN is not set", raw)
	}

	body, _, err := get(ctx, client, "https://api.github.com/repos/morpheus65535/bazarr/contents/"+path+"?ref="+commit, http.Header{
		"Accept": {"application/vnd.github.raw+json"}, "Authorization": {"Bearer " + token},
	})
	if err != nil {
		return "", fmt.Errorf("%w; and %w", raw, err)
	}

	return body, nil
}

// get downloads url, asked with header, and fails on any status but 200.
// again says whether trying again could fix the failure.
func get(ctx context.Context, client *http.Client, url string, header http.Header) (body string, again bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, tryWithin)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", false, err
	}

	if header != nil {
		req.Header = header
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", true, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		again = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500

		return "", again, fmt.Errorf("%s: status %s", url, resp.Status)
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", true, fmt.Errorf("%s: %w", url, err)
	}

	return string(b), false, nil
}

// roundTrip is an http.RoundTripper that answers in memory, so that no
// wait of a test's is a real one.
type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// TestFetchFromAPI has the raw file service fail: the API is asked once
// every try failed, never after a 404.
func TestFetchFromAPI(t *testing.T) {
	t.Parallel()

	const raw, api = "raw.githubusercontent.com", "api.github.com"

	for _, tt := range []struct {
		name      string
		status    int
		wantAsked []string
		want      string
	}{
		{"unavailable", http.StatusServiceUnavailable, []string{raw, raw, raw, api}, "the file"},
		{"not-found", http.StatusNotFound, []string{raw}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var asked []string

				client := &http.Client{Transport: roundTrip(func(r *http.Request) *http.Response {
					asked = append(asked, r.URL.Host)

					answer := httptest.NewRecorder()
					if r.URL.Host == raw {
						answer.WriteHeader(tt.status)
					} else if r.URL.RequestURI() != "/repos/morpheus65535/bazarr/contents/bazarr.py?ref=c0mmit" ||
						r.Header.Get("Authorization") != "Bearer t0ken" || r.Header.Get("Accept") != "application/vnd.github.raw+json" {
						t.Errorf("asked the API for %s, without the token or the raw type", r.URL)
					}

					_, _ = answer.WriteString("the file")

					return answer.Result()
				})}

				got, err := fetch(t.Context(), client, "c0mmit", "bazarr.py", "t0ken")
				if got != tt.want || (err == nil) != (tt.want != "") || !slices.Equal(asked, tt.wantAsked) {
					t.Errorf("fetch() = %q, %v, having asked %q; want %q, having asked %q", got, err, asked, tt.want, tt.wantAsked)
				}
			})
		})
	}
}

// TestNvmrcMajor checks the frontend stage's Node image is on the major
// upstream's frontend/.nvmrc names, which is the Node its own release
// workflows build the frontend with.
func TestNvmrcMajor(t *testing.T) {
	t.Parallel()

	image := capture(t, nodeFROM, "the Containerfile", read(t), "frontend stage on dhi.io/node, pinned by digest")
	nvmrc := strings.TrimSpace(upstreamFile(t, "frontend/.nvmrc"))
	want := capture(t, nvmrcMajor, "frontend/.nvmrc", nvmrc, "Node version")

	if image != want {
		t.Errorf("the frontend stage runs Node %s; frontend/.nvmrc names %s", image, nvmrc)
	}
}

// TestPythonWithinBazarrLimit checks the runtime's Python is no newer than
// the one bazarr.py's start-up check accepts without warning that the
// version is unsupported.
func TestPythonWithinBazarrLimit(t *testing.T) {
	t.Parallel()

	runtime := atoi(t, capture(t, pythonARG, "the Containerfile", read(t), "ARG RUNTIME_IMAGE on dhi.io/python 3.x"))
	limit := atoi(t, capture(t, pyLimit, "bazarr.py", upstreamFile(t, "bazarr.py"), "check_python_version upper limit"))

	if runtime > limit {
		t.Errorf("the runtime is Python 3.%d; bazarr.py supports up to 3.%d", runtime, limit)
	}
}

// TestPostgresRequirement checks the driver python/sources.toml's extra
// stands in for is still the one upstream asks for, at the same lower
// bound.
func TestPostgresRequirement(t *testing.T) {
	t.Parallel()

	got := strings.TrimSpace(upstreamFile(t, "postgres-requirements.txt"))
	if want := "psycopg2-binary>=2.9.5"; got != want {
		t.Errorf("postgres-requirements.txt says %q; python/sources.toml translates %q", got, want)
	}
	// Only extra is read here: divbast-pins -check, in just lint, reads
	// the whole file strictly.
	type extra struct {
		Requirement string `toml:"requirement"`
	}
	var src struct {
		Extra []extra `toml:"extra"`
	}
	if _, err := toml.DecodeFile(sourcesTOML, &src); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(src.Extra, func(e extra) bool { return e.Requirement == "psycopg2>=2.9.5" }) {
		t.Errorf("%s's extra has no psycopg2>=2.9.5, which stands for upstream's psycopg2-binary>=2.9.5", sourcesTOML)
	}
}

// atoi converts a captured number, failing the test on any other text.
func atoi(t *testing.T, s string) int {
	t.Helper()

	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}

	return n
}
