// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/divbast/bazarr-oci-image/internal/pins"
)

const commit = "ffc619947b5ba4e6520e3a0bc70680024e184b2f"

// containerfile is the start of an app's Containerfile, as the tool reads
// it: the commit of the upstream it builds, and DHI's Python.
const containerfile = `ARG APP_VERSION=1.2.0
ARG APP_COMMIT=` + commit + `
ARG RUNTIME_IMAGE=dhi.io/python:3.15.2-debian13@sha256:c6c9414d78bd285be1a4dacfb94ae61732c77019605b1678792823e319b720f6
FROM dhi.io/python:3.15.2-debian13-dev@sha256:c73e2cb9e8d56cfab7f01b99f67b2c830e84e7397dfe666d8bfaf5a69ad0ce85 AS deps
FROM ${RUNTIME_IMAGE}
`

const pinsTxt = `# upstream leaves it unpinned: cryptography>=3.0
cryptography==50.0.2

# builds cryptography and ujson from source
setuptools==82.0.1
`

// requirements is a requirements list of the kinds an app's holds: pins,
// a range, and a package for another platform.
const requirements = `six==1.17.0
ujson==6.0.0 # a C extension
cryptography>=3.0
pywin32==312; sys_platform == 'win32'
`

// upstreamPath is where the test's GitHub serves the upstream's own
// requirements.txt, at the Containerfile's commit.
const upstreamPath = "/owner/app/" + commit + "/requirements.txt"

// bazarrRequirements is an upstream's requirements.txt shaped as Bazarr's:
// a package unpinned, one with a range and a per-line --only-binary, and
// one for another platform. bazarrPath is where the test's GitHub serves it.
const (
	bazarrRequirements = `setuptools
Pillow>=9.0.0 --only-binary=Pillow
pywin32; platform_system == "Windows"
`
	bazarrPath = "/owner/bazarr/" + commit + "/requirements.txt"
)

// servers stands in for GitHub and PyPI, on one server that speaks TLS,
// with each release in yanked yanked on PyPI, for broken metadata. It
// returns the sources and the server's URL.
func servers(t *testing.T, yanked ...string) (src pins.Sources, base string) {
	t.Helper()
	release := func(files ...string) []map[string]any {
		out := make([]map[string]any, 0, len(files))
		for _, f := range files {
			kind := "bdist_wheel"
			if strings.HasSuffix(f, ".tar.gz") {
				kind = "sdist"
			}
			h := sha256.Sum256([]byte(f))
			pulled := slices.ContainsFunc(yanked, func(r string) bool { return strings.HasPrefix(f, r+"-") })
			out = append(out, map[string]any{
				"filename": f, "packagetype": kind, "url": "https://files.example/" + f,
				"digests": map[string]string{"sha256": hex.EncodeToString(h[:])},
				"yanked":  pulled, "yanked_reason": map[bool]any{true: "broken metadata", false: nil}[pulled],
			})
		}
		return out
	}
	// What a release requires, as PyPI's info.requires_dist gives it: six
	// bounds pins.txt's cryptography from above, on the image's Python,
	// and asks for more only of an extra
	requires := map[string][]string{
		"/pypi/six/1.17.0/json": {`cryptography<51,>=40; python_version >= "3.10"`, `cryptography<50; extra == "old"`},
		// A vendored replacement bounds another, in their own environment
		"/pypi/urllib3/2.8.0/json": {"certifi<2027", `brotli>=1.2.0; extra == "brotli"`},
	}
	pypi := map[string][]map[string]any{
		"/pypi/six/1.17.0/json":          release("six-1.17.0-py2.py3-none-any.whl", "six-1.17.0.tar.gz"),
		"/pypi/ujson/6.0.0/json":         release("ujson-6.0.0-cp315-cp315-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "ujson-6.0.0.tar.gz"),
		"/pypi/cryptography/50.0.2/json": release("cryptography-50.0.2-cp311-abi3-manylinux_2_34_x86_64.whl", "cryptography-50.0.2.tar.gz"),
		"/pypi/setuptools/82.0.1/json":   release("setuptools-82.0.1-py3-none-any.whl", "setuptools-82.0.1.tar.gz"),
		"/pypi/pillow/13.0.0/json":       release("pillow-13.0.0-cp315-cp315-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl", "pillow-13.0.0.tar.gz"),
		"/pypi/psycopg2/2.9.13/json":     release("psycopg2-2.9.13.tar.gz"),
		"/pypi/urllib3/2.8.0/json":       release("urllib3-2.8.0-py3-none-any.whl", "urllib3-2.8.0.tar.gz"),
		"/pypi/certifi/2026.11.20/json":  release("certifi-2026.11.20-py3-none-any.whl", "certifi-2026.11.20.tar.gz"),
		"/pypi/msgpack/1.2.4/json":       release("msgpack-1.2.4-cp315-cp315-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "msgpack-1.2.4.tar.gz"),
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == upstreamPath:
			_, _ = w.Write([]byte(requirements))
		case r.URL.Path == bazarrPath:
			_, _ = w.Write([]byte(bazarrRequirements))
		case pypi[r.URL.Path] != nil:
			_ = json.NewEncoder(w).Encode(map[string]any{"urls": pypi[r.URL.Path], "info": map[string]any{"requires_dist": requires[r.URL.Path]}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return pins.Sources{PyPI: &pins.PyPI{Base: srv.URL, Client: srv.Client()}, Client: srv.Client()}, srv.URL
}

// repo writes a repository holding the Containerfile, pins.txt, and
// requirements.in as in, or none when in is empty.
func repo(t *testing.T, in string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "python"), 0o750); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"Containerfile": containerfile, "python/pins.txt": pinsTxt}
	if in != "" {
		files["python/requirements.in"] = in
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))) //nolint:gosec // G304: the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// runIn runs the command in dir, and returns its exit code, stdout and
// stderr.
func runIn(t *testing.T, src pins.Sources, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = run(t.Context(), append([]string{"-C", dir}, args...), src, &out, &errs)
	return code, out.String(), errs.String()
}

// checkLocks holds the files generate wrote in dir to the requirements
// above, merged with pinsTxt, with the files of vendored, the vendored
// replacements' files, in files.txt beside theirs, and their bounds.
func checkLocks(t *testing.T, dir string, vendored ...string) {
	t.Helper()
	lock := read(t, dir, "python/requirements.lock")
	for _, want := range []string{"--no-binary cryptography,ujson\n", "six==1.17.0 \\\n", "cryptography==50.0.2 \\\n", "ujson==6.0.0 \\\n"} {
		if !strings.Contains(lock, want) {
			t.Errorf("requirements.lock =\n%s\nwant it to hold %q", lock, want)
		}
	}
	if strings.Contains(lock, "pywin32") || strings.Contains(lock, "setuptools") {
		t.Errorf("requirements.lock =\n%s\nwant no Windows package and no build backend", lock)
	}
	if b := read(t, dir, "python/build.lock"); !strings.Contains(b, "setuptools==82.0.1 \\\n") {
		t.Errorf("build.lock =\n%s\nwant setuptools 82.0.1", b)
	}
	// Every file either lock lets pip take, by its sha256 and URL, and no other
	files := read(t, dir, "python/files.txt")
	for _, f := range append([]string{"six-1.17.0-py2.py3-none-any.whl", "ujson-6.0.0.tar.gz", "cryptography-50.0.2.tar.gz", "setuptools-82.0.1-py3-none-any.whl"}, vendored...) {
		h := sha256.Sum256([]byte(f))
		if want := hex.EncodeToString(h[:]) + " https://files.example/" + f + "\n"; !strings.Contains(files, want) {
			t.Errorf("files.txt =\n%s\nwant it to hold %q", files, want)
		}
	}
	if n := strings.Count(files, " https://"); n != 4+len(vendored) {
		t.Errorf("files.txt names %d files, want the %d the locks take", n, 4+len(vendored))
	}
	bounds := read(t, dir, "python/renovate-bounds.json")
	for _, want := range []string{
		`"description": "cryptography: upstream asks for >=3.0; six 1.17.0 requires <51,>=40."`,
		`"matchPackageNames": [` + "\n" + `        "cryptography"`,
		`"allowedVersions": "<51,>=3.0,>=40"`,
	} {
		if !strings.Contains(bounds, want) {
			t.Errorf("renovate-bounds.json =\n%s\nwant it to hold %s", bounds, want)
		}
	}
	if n := strings.Count(bounds, `"allowedVersions"`); n != 1+min(len(vendored), 1) {
		t.Errorf("renovate-bounds.json holds %d rules; want cryptography's, and certifi's with the vendored replacements", n)
	}
	if got := read(t, dir, "Containerfile"); got != containerfile {
		t.Error("the Containerfile changed, which the tool only reads")
	}
}

// TestCheckMode is requirements.in holding the app's own requirements.
func TestCheckMode(t *testing.T) {
	t.Parallel()
	src, _ := servers(t)
	dir := repo(t, requirements)

	// Nothing generated yet: stale
	if code, out, _ := runIn(t, src, dir, "-check"); code != 1 || !strings.Contains(out, "+++ python/requirements.lock") {
		t.Errorf("-check before any lock = %d, %q; want 1 and a diff creating the lock", code, out)
	}
	if code, out, errs := runIn(t, src, dir); code != 0 || strings.Contains(out, "Containerfile") {
		t.Fatalf("generate = %d, %q; stderr: %s; want 0, and the Containerfile not written", code, out, errs)
	}
	checkLocks(t, dir)
	if lock := read(t, dir, "python/requirements.lock"); !strings.Contains(lock, "from python/requirements.in\n# and python/pins.txt") {
		t.Errorf("requirements.lock =\n%s\nwant its header to name requirements.in", lock)
	}

	// Current: nothing to say
	if code, out, errs := runIn(t, src, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}

	// A lock edited by hand is stale, and -check writes nothing
	lock := read(t, dir, "python/requirements.lock")
	stale := strings.Replace(lock, "six==1.17.0", "six==1.16.0", 1)
	if err := os.WriteFile(filepath.Join(dir, "python", "requirements.lock"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runIn(t, src, dir, "-check")
	if code != 1 || !strings.Contains(out, "--- python/requirements.lock") || !strings.Contains(out, "-six==1.16.0 \\") || !strings.Contains(out, "+six==1.17.0 \\") {
		t.Errorf("-check of a stale lock = %d,\n%s\nwant 1 and a unified diff of the change", code, out)
	}
	if got := read(t, dir, "python/requirements.lock"); got != stale {
		t.Error("-check rewrote the lock")
	}

	// So are bounds edited by hand
	if err := os.WriteFile(filepath.Join(dir, "python", "requirements.lock"), []byte(lock), 0o600); err != nil {
		t.Fatal(err)
	}
	bounds := read(t, dir, "python/renovate-bounds.json")
	loosened := strings.Replace(bounds, `"<51,>=3.0,>=40"`, `">=3.0"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "python", "renovate-bounds.json"), []byte(loosened), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runIn(t, src, dir, "-check")
	if code != 1 || !strings.Contains(out, "--- python/renovate-bounds.json") || !strings.Contains(out, `+      "allowedVersions": "<51,>=3.0,>=40"`) {
		t.Errorf("-check of loosened bounds = %d,\n%s\nwant 1 and a diff restoring them", code, out)
	}
}

// TestIncludedRequirements is requirements.in naming the upstream's own
// requirements.txt, at the commit the Containerfile pins, by an ARG.
func TestIncludedRequirements(t *testing.T) {
	t.Parallel()
	src, base := servers(t)
	dir := repo(t, "# The upstream's own list, at the commit it is built from\n-r "+base+"/owner/app/${APP_COMMIT}/requirements.txt\n")
	if code, _, errs := runIn(t, src, dir); code != 0 {
		t.Fatalf("generate = %d; stderr: %s", code, errs)
	}
	checkLocks(t, dir)
	if lock := read(t, dir, "python/requirements.lock"); !strings.Contains(lock, base+upstreamPath) {
		t.Errorf("requirements.lock =\n%s\nwant its header to name %s", lock, base+upstreamPath)
	}
	if code, out, errs := runIn(t, src, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}
}

// TestRequirementsRefused is each requirements.in the tool will not read:
// it fails, naming why, and writes nothing.
func TestRequirementsRefused(t *testing.T) {
	t.Parallel()
	src, base := servers(t)
	include := "-r " + base + "/owner/app/${APP_COMMIT}/requirements.txt\n"
	for _, tt := range []struct{ name, in, want string }{
		{"missing", "", "python/requirements.in"},
		{"http", "-r http://example.com/" + commit + "/requirements.txt\n", "https"},
		{"no-commit", "-r " + base + "/owner/app/main/requirements.txt\n", "commit"},
		{"undefined-arg", "-r " + base + "/owner/app/${APP_REF}/requirements.txt\n", "APP_REF"},
		{"two-includes", include + include, "one -r line"},
		{"not-served", "-r " + base + "/owner/app/${APP_COMMIT}/other.txt\n", "404"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, tt.in)
			if code, _, errs := runIn(t, src, dir); code != 1 || !strings.Contains(errs, tt.want) {
				t.Errorf("generate = %d, stderr %q; want 1, naming %q", code, errs, tt.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "python", "requirements.lock")); err == nil {
				t.Error("a lock was written")
			}
		})
	}
}

// TestRequirementsInMixed is requirements.in naming the upstream's own
// requirements.txt by its -r line, with a requirement of its own beside it,
// as Bazarr's names psycopg2 for upstream's psycopg2-binary. The lock holds
// both, under a header naming both. A package both name, or a second -r
// line, is refused.
func TestRequirementsInMixed(t *testing.T) {
	t.Parallel()
	src, base := servers(t)
	include := "-r " + base + "/owner/bazarr/${APP_COMMIT}/requirements.txt\n"
	in := "# Bazarr's own list, at the commit it is built from\n" + include +
		"# psycopg2, built against the image's libpq, for upstream's psycopg2-binary\npsycopg2>=2.9.5\n"
	dir := repo(t, in)
	mixedPins := `# upstream leaves it unpinned: setuptools
setuptools==82.0.1

# upstream leaves it unpinned: Pillow>=9.0.0
Pillow==13.0.0

# upstream leaves it unpinned: psycopg2>=2.9.5
psycopg2==2.9.13
`
	if err := os.WriteFile(filepath.Join(dir, "python", "pins.txt"), []byte(mixedPins), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runIn(t, src, dir)
	if code != 0 {
		t.Fatalf("generate = %d; stderr: %s", code, errs)
	}
	lock := read(t, dir, "python/requirements.lock")
	for _, want := range []string{
		"from python/requirements.in\n# and the requirements it names, " + base + bazarrPath + ",\n",
		"--no-binary pillow,psycopg2\n",
		"setuptools==82.0.1 \\\n",
		"# pins.txt: upstream leaves it unpinned (>=9.0.0); upstream's --only-binary=Pillow is dropped; built from source\npillow==13.0.0 \\\n",
		"# pins.txt: upstream leaves it unpinned (>=2.9.5); built from source\npsycopg2==2.9.13 \\\n",
	} {
		if !strings.Contains(lock, want) {
			t.Errorf("requirements.lock =\n%s\nwant it to hold %q", lock, want)
		}
	}
	if strings.Contains(lock, "pywin32") {
		t.Errorf("requirements.lock =\n%s\nwant no Windows package", lock)
	}
	if want := "note: " + base + bazarrPath + " line 2: Pillow's --only-binary=Pillow is dropped"; !strings.Contains(errs, want) {
		t.Errorf("stderr = %q; want a note holding %q", errs, want)
	}
	if code, out, errs := runIn(t, src, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}

	for _, tt := range []struct{ name, in, want string }{
		{"both-name-it", include + "Pillow>=10\n", "python/requirements.in line 2 asks for Pillow, which " + base + bazarrPath + " asks for too"},
		{"two-includes", include + include + "psycopg2>=2.9.5\n", "one -r line"},
		{"own-line-option", include + "psycopg2>=2.9.5 --hash=sha256:0000\n", "python/requirements.in: line 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, tt.in)
			if err := os.WriteFile(filepath.Join(dir, "python", "pins.txt"), []byte(mixedPins), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, _, errs := runIn(t, src, dir); code != 1 || !strings.Contains(errs, tt.want) {
				t.Errorf("generate = %d, stderr %q; want 1, naming %q", code, errs, tt.want)
			}
		})
	}
}

// TestYankedUpstreamPin is a release the requirements pin with == that
// PyPI has since yanked: pip still installs it, so the tool keeps it, says
// so in the lock and in a note, and exits 0. One pins.txt names is refused.
func TestYankedUpstreamPin(t *testing.T) {
	t.Parallel()
	src, _ := servers(t, "six")
	dir := repo(t, requirements)
	code, _, errs := runIn(t, src, dir)
	if code != 0 {
		t.Fatalf("run() = %d, stderr %q; want 0", code, errs)
	}
	if !strings.Contains(errs, "note: six 1.17.0") || !strings.Contains(errs, "yanked") || !strings.Contains(errs, "broken metadata") {
		t.Errorf("stderr = %q; want a note naming six 1.17.0, yanked, and PyPI's reason", errs)
	}
	if lock := read(t, dir, "python/requirements.lock"); !strings.Contains(lock, "# pinned by upstream; yanked on PyPI: broken metadata\nsix==1.17.0 \\\n") {
		t.Errorf("requirements.lock =\n%s\nwant six's comment to say it is yanked, and why", lock)
	}

	src, _ = servers(t, "cryptography")
	if code, _, errs = runIn(t, src, repo(t, requirements)); code != 1 || !strings.Contains(errs, "cryptography 50.0.2 is yanked") {
		t.Errorf("run() with pins.txt's cryptography yanked = %d, stderr %q; want 1, naming it", code, errs)
	}
}

// TestVendoredLock is pins.txt replacing copies of packages upstream
// carries in its own tree, as Bazarr's libs/: vendored.lock holds them,
// each by the sha256 of its pure wheel, or of its source release for one
// with C code, files.txt lists their files beside the other locks', and
// requirements.lock, the image's own packages, holds none of them. What
// one asks of another bounds it, as in any lock.
func TestVendoredLock(t *testing.T) {
	t.Parallel()
	src, _ := servers(t)
	dir := repo(t, requirements)
	vendored := pinsTxt + `
# replaces upstream's vendored copy, with the release that fixes the advisories the scan reports
urllib3==2.8.0

# replaces upstream's vendored copy, which urllib3 asks for
certifi==2026.11.20

# replaces upstream's vendored copy, built as pure Python
msgpack==1.2.4
`
	if err := os.WriteFile(filepath.Join(dir, "python", "pins.txt"), []byte(vendored), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := runIn(t, src, dir); code != 0 {
		t.Fatalf("generate = %d; stderr: %s", code, errs)
	}
	sum := func(f string) string {
		h := sha256.Sum256([]byte(f))
		return hex.EncodeToString(h[:])
	}
	lock := read(t, dir, "python/vendored.lock")
	for _, want := range []string{
		"# Generated by go run ./cmd/divbast-pins from python/pins.txt: the releases that replace\n" +
			"# upstream's vendored copies of these packages, which the build installs over them.\n" +
			"# Do not edit it: change the pins, then run go run ./cmd/divbast-pins again.\n" +
			"--no-binary msgpack\n",
		"# pins.txt: replaces upstream's vendored copy, which urllib3 asks for\ncertifi==2026.11.20 \\\n    --hash=sha256:" + sum("certifi-2026.11.20-py3-none-any.whl") + "\n",
		"# pins.txt: replaces upstream's vendored copy, built as pure Python; built from source\nmsgpack==1.2.4 \\\n    --hash=sha256:" + sum("msgpack-1.2.4.tar.gz") + "\n",
		"urllib3==2.8.0 \\\n    --hash=sha256:" + sum("urllib3-2.8.0-py3-none-any.whl") + "\n",
	} {
		if !strings.Contains(lock, want) {
			t.Errorf("vendored.lock =\n%s\nwant it to hold %q", lock, want)
		}
	}
	checkLocks(t, dir, "certifi-2026.11.20-py3-none-any.whl", "msgpack-1.2.4.tar.gz", "urllib3-2.8.0-py3-none-any.whl")
	if req := read(t, dir, "python/requirements.lock"); strings.Contains(req, "urllib3") || strings.Contains(req, "certifi") || strings.Contains(req, "msgpack") {
		t.Errorf("requirements.lock =\n%s\nwant none of the vendored replacements", req)
	}
	if bounds := read(t, dir, "python/renovate-bounds.json"); !strings.Contains(bounds, `"description": "certifi: urllib3 2.8.0 requires <2027."`) {
		t.Errorf("renovate-bounds.json =\n%s\nwant certifi bounded by urllib3", bounds)
	}
	if code, out, errs := runIn(t, src, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}
	if err := os.WriteFile(filepath.Join(dir, "python", "vendored.lock"), []byte(strings.Replace(lock, "msgpack==1.2.4", "msgpack==1.2.1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runIn(t, src, dir, "-check"); code != 1 || !strings.Contains(out, "+msgpack==1.2.4 \\") {
		t.Errorf("-check of a stale vendored.lock = %d,\n%s\nwant 1 and a diff restoring it", code, out)
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"extra"}, pins.Sources{}, &stdout, &stderr); code != 2 {
		t.Errorf("run(extra) = %d, want 2", code)
	}
}

// TestTyFollowsPython checks ty.toml's python-version is the
// Containerfile's Python, held by -check and written with the locks, so
// the pull request that brings a new DHI Python minor moves it too; and a
// repository with no ty.toml, as an app with no Python of its own, gets
// none.
func TestTyFollowsPython(t *testing.T) {
	t.Parallel()
	src, _ := servers(t)
	dir := repo(t, requirements)
	if code, out, errs := runIn(t, src, dir); code != 0 || strings.Contains(out, "ty.toml") {
		t.Fatalf("generate with no ty.toml = %d, %q; stderr: %s; want 0, and no ty.toml", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "ty.toml")); err == nil {
		t.Error("generate wrote a ty.toml where there was none")
	}
	const ty = "[environment]\npython-version = \"3.14\"\n\n[terminal]\nerror-on-warning = true\n"
	if err := os.WriteFile(filepath.Join(dir, "ty.toml"), []byte(ty), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runIn(t, src, dir, "-check"); code != 1 || !strings.Contains(out, "--- ty.toml") || !strings.Contains(out, `+python-version = "3.15"`) {
		t.Errorf("-check of ty.toml on 3.14 = %d,\n%s\nwant 1 and a diff moving it to the Containerfile's 3.15", code, out)
	}
	if code, out, errs := runIn(t, src, dir); code != 0 || !strings.Contains(out, "wrote ty.toml") {
		t.Fatalf("generate = %d, %q; stderr: %s; want 0, and ty.toml written", code, out, errs)
	}
	if got, want := read(t, dir, "ty.toml"), strings.Replace(ty, "3.14", "3.15", 1); got != want {
		t.Errorf("ty.toml = %q, want %q", got, want)
	}
}
