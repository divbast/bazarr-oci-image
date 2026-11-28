// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testPython = "/app/venv/bin/python"

// recorder is a run function that records what serve gave it, and returns
// code.
type recorder struct {
	argv, env []string
	calls     int
	code      int
}

func (r *recorder) run(_ context.Context, argv, env []string) (int, error) {
	r.calls++
	r.argv, r.env = argv, env
	return r.code, nil
}

// TestServeRefusesUnwritableConfig: a /config the image's user cannot
// write to stops serve before Bazarr starts, with one line that says so.
func TestServeRefusesUnwritableConfig(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: read-only on purpose
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
	var r recorder
	var stderr bytes.Buffer
	code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr)
	if code != 1 {
		t.Errorf("serve() = %d, want 1", code)
	}
	if want := fmt.Sprintf("divbast-bazarr: %s is not writable by uid %d: ", dir, os.Getuid()); !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("stderr = %q, want it to start %q", stderr.String(), want)
	}
	if n := strings.Count(stderr.String(), "\n"); n != 1 {
		t.Errorf("stderr = %q, %d lines, want one", stderr.String(), n)
	}
	if r.calls != 0 {
		t.Errorf("serve started Bazarr %d times, want none", r.calls)
	}
}

// TestArgsPassThrough: serve runs Bazarr's launcher unchanged, with the
// image's settings first and the user's arguments after them, in an
// environment whose TMPDIR is the writable /config/tmp, and passes on the
// code it ends with.
func TestArgsPassThrough(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := recorder{code: 151}
	var stderr bytes.Buffer
	code := serve(t.Context(), testPython, dir, []string{"--debug"}, []string{"HOME=/home/nonroot", "TMPDIR=/tmp", "LC_ALL=C.UTF-8"}, r.run, &stderr)
	if code != 151 || stderr.Len() != 0 {
		t.Errorf("serve() = %d, %q; want 151, nothing", code, stderr.String())
	}
	want := []string{testPython, "-u", "/app/bazarr.py", "--config", dir, "--no-update", "--port", "8080", "--debug"}
	if !slices.Equal(r.argv, want) {
		t.Errorf("argv = %q, want %q", r.argv, want)
	}
	tmp := filepath.Join(dir, "tmp")
	cache := filepath.Join(dir, "cache")
	if wantEnv := []string{"HOME=/home/nonroot", "LC_ALL=C.UTF-8", "TMPDIR=" + tmp, "XDG_CACHE_HOME=" + cache}; !slices.Equal(r.env, wantEnv) {
		t.Errorf("env = %q, want %q", r.env, wantEnv)
	}
	fi, err := os.Stat(tmp)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v; want a folder of mode 0700", tmp, fi, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".divbast-write-check*")); len(left) > 0 {
		t.Errorf("the write check's file is left behind: %q", left)
	}

	// No arguments: the image's alone
	if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 151 || !slices.Equal(r.argv, want[:len(want)-1]) {
		t.Errorf("serve() with no arguments = %d, argv %q; want 151, %q", code, r.argv, want[:len(want)-1])
	}
}

// TestCacheInConfig: serve gives Bazarr XDG_CACHE_HOME at /config/cache,
// created 0700 as /config/tmp is, in place of any the environment holds,
// so that a library that caches under it, as stevedore caches entry
// points in python-entrypoints there, writes in /config, and not in a
// home directory on the image's root.
func TestCacheInConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := recorder{code: 0}
	var stderr bytes.Buffer
	if code := serve(t.Context(), testPython, dir, nil, []string{"XDG_CACHE_HOME=/home/nonroot/.cache", "HOME=/home/nonroot"}, r.run, &stderr); code != 0 {
		t.Fatalf("serve() = %d, %q; want 0", code, stderr.String())
	}
	cache := filepath.Join(dir, "cache")
	var got []string
	for _, kv := range r.env {
		if strings.HasPrefix(kv, "XDG_CACHE_HOME=") {
			got = append(got, kv)
		}
	}
	if want := []string{"XDG_CACHE_HOME=" + cache}; !slices.Equal(got, want) {
		t.Errorf("XDG_CACHE_HOME in Bazarr's environment = %q, want %q", got, want)
	}
	fi, err := os.Stat(cache)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v; want a folder of mode 0700", cache, fi, err)
	}
}

// TestServeNeedsPython: a binary built without the image's Python path
// refuses to guess one.
func TestServeNeedsPython(t *testing.T) {
	t.Parallel()
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), "", t.TempDir(), nil, nil, r.run, &stderr); code != 1 || r.calls != 0 || !strings.HasPrefix(stderr.String(), "divbast-bazarr: ") {
		t.Errorf("serve() with no Python = %d, %d starts, %q; want 1, none, one line", code, r.calls, stderr.String())
	}
}

// TestServeIgnoresStaleCheckFile: a write-check file another user left
// behind, which this one cannot write, does not make a writable /config
// look unwritable, and is left alone.
func TestServeIgnoresStaleCheckFile(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only file")
	}
	dir := t.TempDir()
	stale := filepath.Join(dir, ".divbast-write-check")
	if err := os.WriteFile(stale, []byte("someone else's"), 0o400); err != nil {
		t.Fatal(err)
	}
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
		t.Errorf("serve() beside a stale check file = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
	}
	if b, err := os.ReadFile(stale); err != nil || string(b) != "someone else's" { //nolint:gosec // G304: the test's own file
		t.Errorf("the stale file is now %q, %v; want it untouched", b, err)
	}
	left, err := filepath.Glob(filepath.Join(dir, ".divbast-write-check*"))
	if err != nil || len(left) != 1 {
		t.Errorf("write-check files left: %q, %v; want the stale one alone", left, err)
	}
}

// TestServeRefusesForeignEntries: a /config whose top folder the image's
// user can write, but where something Bazarr writes, as another image
// leaves it owned by its own user, cannot be written, or a folder of
// them cannot be entered, stops serve before Bazarr starts, with one line
// that names it and says what to do, and not Bazarr's own tracebacks
// seconds later.
func TestServeRefusesForeignEntries(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only files and folders")
	}
	for _, tt := range []struct {
		name string
		// lock is the entry made unwritable, or, ending in /, a folder
		// made unwritable; mode is the mode it is given.
		lock string
		mode os.FileMode
	}{
		{"config folder", "config", 0o500},
		{"config folder not enterable", "config", 0o600},
		{"settings", "config/config.yaml", 0o400},
		{"db folder", "db", 0o500},
		{"database", "db/bazarr.db", 0o400},
		{"write-ahead log", "db/bazarr.db-wal", 0o400},
		{"shared memory", "db/bazarr.db-shm", 0o400},
		{"log folder", "log", 0o500},
		{"log", "log/bazarr.log", 0o400},
		{"backup", "backup", 0o500},
		{"cache", "cache", 0o500},
		{"restore", "restore", 0o500},
		{"tmp", "tmp", 0o500},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, d := range []string{"config", "db", "log", "backup", "cache", "restore", "tmp"} {
				if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{"config/config.yaml", "db/bazarr.db", "db/bazarr.db-wal", "db/bazarr.db-shm", "log/bazarr.log"} {
				if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			locked := filepath.Join(dir, tt.lock)
			if err := os.Chmod(locked, tt.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
			var r recorder
			var stderr bytes.Buffer
			code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr)
			want := fmt.Sprintf("divbast-bazarr: %s cannot be written by uid %d (permission denied). "+
				"Bazarr writes everything in %s, so give it, and everything in it, to uid %d: "+
				"chown -R %d:%d <dir> as root, for the folder <dir> mounted there\n",
				locked, os.Getuid(), dir, os.Getuid(), os.Getuid(), os.Getgid())
			if code != 1 || stderr.String() != want {
				t.Errorf("serve() = %d, %q; want 1, %q", code, stderr.String(), want)
			}
			if r.calls != 0 {
				t.Errorf("serve started Bazarr %d times, want none", r.calls)
			}
		})
	}
}

// TestServeNamesFirstForeignEntry: with more than one entry another user
// owns, the line names the first that Bazarr would meet, its settings'
// folder before its database's, and an entry Bazarr does not write, such
// as a read-only file a user keeps in /config, stops nothing.
func TestServeNamesFirstForeignEntry(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only folders")
	}
	dir := t.TempDir()
	for _, d := range []string{"db", "config"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, d), 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
	}
	var r recorder
	var stderr bytes.Buffer
	if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 1 || !strings.HasPrefix(stderr.String(), "divbast-bazarr: "+filepath.Join(dir, "config")+" cannot be written") {
		t.Errorf("serve() = %d, %q; want 1, naming %s", code, stderr.String(), filepath.Join(dir, "config"))
	}

	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "notes.txt"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	var r2 recorder
	if code := serve(t.Context(), testPython, other, nil, nil, r2.run, &stderr); code != 0 || r2.calls != 1 {
		t.Errorf("serve() beside a read-only file of the user's own = %d, %d starts; want 0, one", code, r2.calls)
	}
}

// TestServeEmptiesTmp: serve empties /config/tmp before Bazarr starts,
// so that the temporary files of a run that was killed do not pile up
// there; it keeps the folder itself, and removes a link in it without
// following it.
func TestServeEmptiesTmp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "sub", "deeper"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"left.srt", "sub/part", "sub/deeper/more"} {
		if err := os.WriteFile(filepath.Join(tmp, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(kept, []byte("elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	r := recorder{}
	var stderr bytes.Buffer
	if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
		t.Fatalf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
	}
	left, err := os.ReadDir(tmp)
	if err != nil || len(left) != 0 {
		t.Errorf("%s holds %v, %v; want it there, and empty", tmp, left, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "elsewhere" { //nolint:gosec // G304: the test's own file
		t.Errorf("the file the link led to is now %q, %v; want it untouched", b, err)
	}
}

// TestServeReplacesLinkedTmp: a /config/tmp that is a link, to a folder
// outside /config, or anything else but a folder, is removed itself,
// never what it leads to, and a real folder of mode 0700 made in its
// place, which serve then empties: emptying the link would empty the
// folder it leads to.
func TestServeReplacesLinkedTmp(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		make func(t *testing.T, tmp string) (check func(t *testing.T))
	}{
		{"link to a folder", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			outside := t.TempDir()
			kept := filepath.Join(outside, "kept")
			if err := os.WriteFile(kept, []byte("elsewhere"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, tmp); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T) {
				t.Helper()
				if b, err := os.ReadFile(kept); err != nil || string(b) != "elsewhere" { //nolint:gosec // G304: the test's own file
					t.Errorf("the file in the folder tmp led to is now %q, %v; want it untouched", b, err)
				}
			}
		}},
		{"link to nothing", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), tmp); err != nil {
				t.Fatal(err)
			}
			return func(*testing.T) {}
		}},
		{"a file", func(t *testing.T, tmp string) func(t *testing.T) {
			t.Helper()
			if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func(*testing.T) {}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tmp := filepath.Join(dir, "tmp")
			check := tt.make(t, tmp)
			var r recorder
			var stderr bytes.Buffer
			if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
				t.Fatalf("serve() = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
			}
			check(t)
			fi, err := os.Lstat(tmp)
			if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v, %v; want a real folder of mode 0700", tmp, fi, err)
			}
			if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
				t.Errorf("%s holds %v, %v; want it empty", tmp, left, err)
			}
		})
	}
}

// TestServeJudgesLinkedEntryByTarget: the check on what Bazarr writes
// follows a link, since it only reads, with access(2), and so judges the
// place Bazarr would write to: a log/ linked to a folder on another
// volume that uid 65532 can write passes, and one it cannot write is
// refused, with the line naming log/ by its path in /config.
func TestServeJudgesLinkedEntryByTarget(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only folders")
	}
	t.Run("writable target", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(dir, "log")); err != nil {
			t.Fatal(err)
		}
		var r recorder
		var stderr bytes.Buffer
		if code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr); code != 0 || r.calls != 1 || stderr.Len() != 0 {
			t.Errorf("serve() with log/ linked to a writable folder = %d, %d starts, %q; want 0, one, nothing", code, r.calls, stderr.String())
		}
	})
	t.Run("target another's", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := t.TempDir()
		if err := os.Chmod(target, 0o500); err != nil { //nolint:gosec // G302: read-only on purpose
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(target, 0o700) }) //nolint:gosec // G302: so t.TempDir can remove it
		link := filepath.Join(dir, "log")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		var r recorder
		var stderr bytes.Buffer
		code := serve(t.Context(), testPython, dir, nil, nil, r.run, &stderr)
		if want := "divbast-bazarr: " + link + " cannot be written by uid "; code != 1 || r.calls != 0 || !strings.HasPrefix(stderr.String(), want) {
			t.Errorf("serve() with log/ linked to a read-only folder = %d, %d starts, %q; want 1, none, a line starting %q", code, r.calls, stderr.String(), want)
		}
	})
}
