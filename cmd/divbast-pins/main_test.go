// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divbast/bazarr-oci-image/internal/pins"
)

const commit = "ffc619947b5ba4e6520e3a0bc70680024e184b2f"

// containerfile is the start of the image's Containerfile, as the tool
// reads it: the commit of Bazarr it builds, and DHI's Python.
const containerfile = `ARG BAZARR_VERSION=1.6.2
ARG BAZARR_COMMIT=` + commit + `
ARG RUNTIME_IMAGE=dhi.io/python:3.13.18-debian13@sha256:0a2adb09556ce899dd34c7294b312381163ab72ba9fabc848e7236854f0a7954
FROM dhi.io/python:3.13.18-debian13-dev@sha256:4faac7ac990d828d0903e3045b8b4a76acc8823d8484f6c086ae6e4cb061ed77 AS deps
FROM ${RUNTIME_IMAGE}
`

// upstreamPath is where the test's GitHub serves Bazarr's own
// requirements.txt, at the Containerfile's commit.
const upstreamPath = "/owner/app/" + commit + "/requirements.txt"

// wheel writes a pure wheel of name at version into dir, as a package
// index would serve it, requiring each of requires.
func wheel(t *testing.T, dir, name, version string, requires ...string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	// A wheel's file name and its metadata folder spell the name with '_'
	file := strings.ReplaceAll(name, "-", "_")
	info := file + "-" + version + ".dist-info/"
	for path, text := range map[string]string{
		file + "/__init__.py": "",
		info + "METADATA":     "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\n" + requiresDist(requires),
		info + "WHEEL":        "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
		info + "RECORD":       "",
	} {
		w, err := z.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file+"-"+version+"-py3-none-any.whl"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// requiresDist is the METADATA lines that require each of requires.
func requiresDist(requires []string) string {
	var b strings.Builder
	for _, r := range requires {
		b.WriteString("Requires-Dist: " + r + "\n")
	}
	return b.String()
}

// server is the test's stand-in for GitHub: what it serves can change
// while a test runs, and a path in failing is answered 503 that many
// times first.
type server struct {
	mu       sync.Mutex
	upstream string
	failing  map[string]int
}

func (s *server) set(upstream string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upstream = upstream
}

// fixture is a repository whose Bazarr requirements.txt is upstream,
// until the server changes it, served by a stand-in for GitHub, and a uv
// that resolves offline from a directory of wheels alone, with a cache of
// its own, which holds demo 1.0 and 2.0, gdrive 1.0, divbast-reader 1.0,
// which requires divbast-nose 1.0, setuptools for the build group, and
// divbast-certs 1.0 and 2.0 for the vendored group.
// python/sources.toml is sources, with BASE for the server's URL.
func fixture(t *testing.T, upstream, sources string) (up *pins.Upstream, dir string, srv *server, log *bytes.Buffer) {
	t.Helper()
	srv = &server{upstream: upstream, failing: map[string]int{}}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		switch {
		case srv.failing[r.URL.Path] > 0:
			srv.failing[r.URL.Path]--
			http.Error(w, "busy", http.StatusServiceUnavailable)
		case r.URL.Path == upstreamPath:
			_, _ = w.Write([]byte(srv.upstream))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	wheels := t.TempDir()
	wheel(t, wheels, "demo", "1.0")
	wheel(t, wheels, "demo", "2.0")
	wheel(t, wheels, "gdrive", "1.0")
	wheel(t, wheels, "divbast-reader", "1.0", "divbast-nose>=1")
	wheel(t, wheels, "divbast-nose", "1.0")
	wheel(t, wheels, "setuptools", "80.0")
	wheel(t, wheels, "divbast-certs", "1.0")
	wheel(t, wheels, "divbast-certs", "2.0")
	dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "python"), 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "Containerfile", containerfile)
	write(t, dir, "python/sources.toml", strings.ReplaceAll(sources, "BASE", ts.URL))
	log = &bytes.Buffer{}
	return &pins.Upstream{
		Client: ts.Client(),
		Delays: []time.Duration{time.Millisecond, time.Millisecond},
		Log:    log,
		UV:     pins.UV{Path: "uv", Env: []string{"UV_OFFLINE=1", "UV_FIND_LINKS=" + wheels, "UV_CACHE_DIR=" + t.TempDir()}},
	}, dir, srv, log
}

// sources is python/sources.toml as the image's names Bazarr's
// requirements.txt, leaving gdrive out, with BASE for the server's URL,
// and one release in vendored.
const sources = `requirements = ["BASE/owner/app/${BAZARR_COMMIT}/requirements.txt"]
extra = []
leave_out = [{ name = "GDrive", reason = "the image does not install Google Drive support" }]
drop = []
build = ["setuptools"]
vendored = ["divbast-certs<2"]
`

// dropping is sources with nose dropped.
var dropping = strings.Replace(sources, "drop = []", `drop = [{ name = "divbast-nose", reason = "divbast-reader requires it and never imports it" }]`, 1)

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))) //nolint:gosec // G304: the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runIn runs the command in dir, and returns its exit code, stdout and
// stderr.
func runIn(t *testing.T, up *pins.Upstream, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = run(t.Context(), append([]string{"-C", dir}, args...), up, &out, &errs)
	return code, out.String(), errs.String()
}

// TestGenerateAndCheck writes the project and its lock, then holds them:
// -check passes on what it wrote, names the difference in a
// pyproject.toml edited by hand, and fails, with uv's word, on a uv.lock
// edited by hand; -check writes nothing. The package sources.toml leaves out is
// in neither file.
func TestGenerateAndCheck(t *testing.T) {
	t.Parallel()
	up, dir, _, _ := fixture(t, "demo>=1\nGDrive>=1 ; sys_platform == 'linux'\n", sources)

	if code, out, _ := runIn(t, up, dir, "-check"); code != 1 || !strings.Contains(out, "+++ pyproject.toml") {
		t.Errorf("-check before any project = %d, %q; want 1 and a diff creating pyproject.toml", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "pyproject.toml")); err == nil {
		t.Error("-check wrote pyproject.toml")
	}
	code, out, errs := runIn(t, up, dir)
	if code != 0 || out != "wrote pyproject.toml\nwrote uv.lock\n" || errs != "" {
		t.Fatalf("generate = %d, %q; stderr: %s; want 0, and both written", code, out, errs)
	}
	if read(t, dir, "Containerfile") != containerfile {
		t.Error("the Containerfile was rewritten")
	}
	pyproject, lock := read(t, dir, "pyproject.toml"), read(t, dir, "uv.lock")
	if strings.Contains(pyproject, "gdrive") || strings.Contains(lock, "gdrive") {
		t.Errorf("pyproject.toml =\n%s\nuv.lock =\n%s\nwant neither to name gdrive, which sources.toml leaves out", pyproject, lock)
	}
	if !strings.Contains(lock, "name = \"demo\"\nversion = \"2.0\"") || !strings.Contains(lock, `exclude-newer-span = "P3D"`) {
		t.Errorf("uv.lock =\n%s\nwant demo 2.0, held 3 days", lock)
	}
	if !strings.Contains(pyproject, "vendored = [\n    \"divbast-certs<2\",\n]\n") || !strings.Contains(lock, "name = \"divbast-certs\"\nversion = \"1.0\"") {
		t.Errorf("pyproject.toml =\n%s\nuv.lock =\n%s\nwant the vendored group, and divbast-certs locked within its <2", pyproject, lock)
	}
	if code, out, errs = runIn(t, up, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}

	// pyproject.toml edited by hand
	write(t, dir, "pyproject.toml", strings.Replace(pyproject, `"demo>=1"`, `"demo>=1,<2"`, 1))
	code, out, errs = runIn(t, up, dir, "-check")
	if code != 1 || !strings.Contains(out, `-    "demo>=1,<2",`) || !strings.Contains(out, `+    "demo>=1",`) || !strings.Contains(errs, "python/sources.toml") {
		t.Errorf("-check of an edited pyproject.toml = %d,\n%s\n%s\nwant 1 and a diff naming the change", code, out, errs)
	}
	if read(t, dir, "pyproject.toml") == pyproject {
		t.Error("-check rewrote pyproject.toml")
	}
	write(t, dir, "pyproject.toml", pyproject)

	// uv.lock edited by hand
	write(t, dir, "uv.lock", strings.Replace(lock, `name = "setuptools"`, `name = "setuptool"`, 1))
	if code, _, errs = runIn(t, up, dir, "-check"); code != 1 || !strings.Contains(errs, "uv.lock is not what pyproject.toml resolves to") {
		t.Errorf("-check of an edited uv.lock = %d, %q; want 1, naming uv.lock", code, errs)
	}
}

// TestKeepsLockedVersions is upstream widening a range: the version
// uv.lock holds still meets it, so it stays, and only a resolve that
// Renovate's lock maintenance runs moves it.
func TestKeepsLockedVersions(t *testing.T) {
	t.Parallel()
	up, dir, srv, _ := fixture(t, "demo<2\ngdrive\n", sources)
	if code, _, errs := runIn(t, up, dir); code != 0 {
		t.Fatalf("generate = %d; stderr: %s", code, errs)
	}
	srv.set("demo>=1\ngdrive\n")
	if code, out, errs := runIn(t, up, dir); code != 0 || out != "wrote pyproject.toml\nwrote uv.lock\n" {
		t.Fatalf("generate after upstream moved = %d, %q; stderr: %s", code, out, errs)
	}
	if lock := read(t, dir, "uv.lock"); !strings.Contains(lock, "name = \"demo\"\nversion = \"1.0\"") {
		t.Errorf("uv.lock =\n%s\nwant demo 1.0 kept", lock)
	}
}

// TestWritesAllOrNone is each way a run fails after it has begun: a set
// uv cannot resolve, a package left out that upstream no longer names,
// and a server that keeps failing for upstream's requirements.txt. Each
// fails naming why, and writes nothing.
func TestWritesAllOrNone(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, upstream, failing string
		want                    []string
	}{
		{"unsatisfiable", "demo>=3\ngdrive\n", "", []string{"No solution found", "demo"}},
		{"stale-leave-out", "demo\n", "", []string{"leaves out GDrive, which upstream's requirements do not name: remove it"}},
		{"upstream-busy", "demo\ngdrive\n", upstreamPath, []string{"requirements.txt", "503"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			up, dir, srv, log := fixture(t, tt.upstream, sources)
			if tt.failing != "" {
				srv.mu.Lock()
				srv.failing[tt.failing] = 5
				srv.mu.Unlock()
			}
			code, out, errs := runIn(t, up, dir)
			if code != 1 || out != "" {
				t.Errorf("generate = %d, %q; want 1 and nothing written", code, out)
			}
			for _, w := range tt.want {
				if !strings.Contains(errs, w) {
					t.Errorf("stderr = %q; want it to name %q", errs, w)
				}
			}
			if read(t, dir, "Containerfile") != containerfile {
				t.Error("the Containerfile was rewritten")
			}
			for _, f := range []string{"pyproject.toml", "uv.lock"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
					t.Errorf("%s was written", f)
				}
			}
			if tt.failing != "" && strings.Count(log.String(), "retrying") != 2 {
				t.Errorf("log = %q; want two retries, for three attempts", log.String())
			}
		})
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"extra"}, &pins.Upstream{}, &stdout, &stderr); code != 2 {
		t.Errorf("run(extra) = %d, want 2", code)
	}
}

// TestTyFollowsPython checks ty.toml's python-version is the
// Containerfile's Python, held by -check and written with the project, so
// the pull request that brings a new DHI Python minor moves it too.
func TestTyFollowsPython(t *testing.T) {
	t.Parallel()
	up, dir, _, _ := fixture(t, "demo\ngdrive\n", sources)
	const ty = "[environment]\npython-version = \"3.12\"\n\n[terminal]\nerror-on-warning = true\n"
	write(t, dir, "ty.toml", ty)
	if code, out, _ := runIn(t, up, dir, "-check"); code != 1 || !strings.Contains(out, "--- ty.toml") || !strings.Contains(out, `+python-version = "3.13"`) {
		t.Errorf("-check of ty.toml on 3.12 = %d,\n%s\nwant 1 and a diff moving it to the Containerfile's 3.13", code, out)
	}
	if code, out, errs := runIn(t, up, dir); code != 0 || !strings.Contains(out, "wrote ty.toml") {
		t.Fatalf("generate = %d, %q; stderr: %s; want 0, and ty.toml written", code, out, errs)
	}
	if got, want := read(t, dir, "ty.toml"), strings.Replace(ty, "3.12", "3.13", 1); got != want {
		t.Errorf("ty.toml = %q, want %q", got, want)
	}
}

// TestDrop is a package, divbast-reader, that requires another,
// divbast-nose. With divbast-nose in sources.toml's drop, pyproject.toml
// overrides it with a marker no platform meets, and uv locks
// divbast-reader without it; -check fails, naming the override, once it
// is taken out of pyproject.toml. A drop no package requires any more,
// one the project's own dependencies name, and one vendored names, each
// fail, and nothing is written.
func TestDrop(t *testing.T) {
	t.Parallel()
	up, dir, _, _ := fixture(t, "divbast-reader\ngdrive\n", dropping)
	if code, out, errs := runIn(t, up, dir); code != 0 || !strings.Contains(out, "wrote uv.lock") {
		t.Fatalf("generate = %d, %q; stderr: %s", code, out, errs)
	}
	const override = "override-dependencies = [\n    \"divbast-nose ; sys_platform == 'never'\",\n]\n"
	pyproject, lock := read(t, dir, "pyproject.toml"), read(t, dir, "uv.lock")
	if !strings.Contains(pyproject, override) || !strings.Contains(lock, `name = "divbast-reader"`) || strings.Contains(lock, "[[package]]\nname = \"divbast-nose\"") {
		t.Errorf("pyproject.toml =\n%s\nuv.lock =\n%s\nwant divbast-nose overridden, and divbast-reader locked without it", pyproject, lock)
	}
	if code, out, errs := runIn(t, up, dir, "-check"); code != 0 || out != "" {
		t.Errorf("-check when current = %d, %q (stderr %q); want 0 and nothing", code, out, errs)
	}
	write(t, dir, "pyproject.toml", strings.Replace(pyproject, override, "", 1))
	if code, out, _ := runIn(t, up, dir, "-check"); code != 1 || !strings.Contains(out, "+override-dependencies = [") {
		t.Errorf("-check with the override removed = %d,\n%s\nwant 1 and a diff putting it back", code, out)
	}
	for name, tt := range map[string]struct{ upstream, want string }{
		"no-longer-needed": {"demo\ngdrive\n", "drop divbast-nose is no longer needed"},
		"named-directly":   {"divbast-reader\ndivbast-nose\ngdrive\n", "drop divbast-nose: the project's own dependencies name it"},
		"named-vendored":   {"divbast-reader\ngdrive\n", "drop divbast-nose: build or vendored names it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := dropping
			if name == "named-vendored" {
				src = strings.Replace(src, `vendored = ["divbast-certs<2"]`, `vendored = ["divbast-certs<2", "divbast-nose"]`, 1)
			}
			up, dir, _, _ := fixture(t, tt.upstream, src)
			code, out, errs := runIn(t, up, dir)
			if code != 1 || out != "" || !strings.Contains(errs, tt.want) {
				t.Errorf("generate = %d, %q, stderr %q; want 1, nothing written, and %q", code, out, errs, tt.want)
			}
		})
	}
}
