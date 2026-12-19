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
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

// containerfile is the Containerfile, from this package's directory.
const containerfile = "../../Containerfile"

// sourcesTOML is what divbast/ci's divbast-pins resolves the image's
// Python packages from, whose extra names psycopg2 for upstream's
// psycopg2-binary.
const sourcesTOML = "../../python/sources.toml"

// fetchWithin bounds one file's download, retries included.
const fetchWithin = 2 * time.Minute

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
// pins, from GitHub's raw file service, with three tries.
func upstreamFile(t *testing.T, path string) string {
	t.Helper()

	commit := capture(t, commitARG, "the Containerfile", read(t), "ARG BAZARR_COMMIT")
	url := "https://raw.githubusercontent.com/morpheus65535/bazarr/" + commit + "/" + path

	ctx, cancel := context.WithTimeout(t.Context(), fetchWithin)
	defer cancel()

	var last error

	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				t.Fatalf("%s: %v", url, ctx.Err())
			case <-time.After(time.Duration(try) * 5 * time.Second):
			}
		}

		body, err := get(ctx, url)
		if err == nil {
			return body
		}

		last = err
	}

	t.Fatalf("%s: %v", url, last)

	return ""
}

// get downloads url, and fails on any status but 200.
func get(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %s", resp.Status)
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}

	return string(b), nil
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
