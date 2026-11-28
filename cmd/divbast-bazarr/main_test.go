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
