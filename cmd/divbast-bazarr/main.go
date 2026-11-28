// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-bazarr is the image's PID 1, which runs Bazarr's own
// launcher, and its health check and version.
//
// Usage:
//
//	divbast-bazarr serve [bazarr arguments…]  run Bazarr, and stop it when told
//	divbast-bazarr health                     the Python layer's probe, until Bazarr's own
//	divbast-bazarr version                    print the version
//
// serve checks it can write /config, creates /config/tmp, which TMPDIR
// names for Bazarr, and runs upstream's launcher unchanged:
//
//	<python> -u /app/bazarr.py --config /config --no-update --port 8080 [bazarr arguments…]
//
// with the image's Python, as the build found it. A SIGTERM or SIGINT it
// gets becomes one SIGINT to Bazarr's process group, which Bazarr stops
// cleanly on; such a stop exits 0. When Bazarr ends on its own, serve
// exits with its launcher's code. It writes none of Bazarr's settings.
//
// Exit codes:
//
//	0    healthy, the version printed, or a stop serve was sent that
//	     Bazarr ended cleanly
//	1    /config could not be prepared, Bazarr could not be started, or
//	     health did not hold
//	2    the command line is wrong
//	137  Bazarr did not stop within the bound, and was killed
//	*    any other: the code Bazarr's launcher exited with on its own
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/divbast/bazarr-oci-image/internal/probe"
	"github.com/divbast/bazarr-oci-image/internal/supervise"
)

// version is set at build time, with -ldflags "-X main.version=…": the
// Bazarr version the image is built from.
var version = "dev"

// python is set at build time, with -ldflags "-X main.python=…": the
// interpreter of the image's venv, as the build found it. Unset, serve
// refuses to start.
var python string

// configDir is where Bazarr keeps all its state.
const configDir = "/config"

// writeCheck is the file serve writes and removes in /config, to learn
// whether Bazarr can write there before Bazarr finds out halfway through
// its start.
const writeCheck = ".divbast-write-check"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch cmd, args := os.Args[1], os.Args[2:]; {
	case cmd == "serve":
		os.Exit(serve(context.Background(), python, configDir, args, os.Environ(), supervise.Run, os.Stderr))
	case cmd == "health" && len(args) == 0:
		os.Exit(probe.Probe(context.Background(), "http://127.0.0.1:8080/", "http://127.0.0.1:8080/healthz", os.Stderr))
	case cmd == "version" && len(args) == 0:
		fmt.Println("divbast-bazarr", version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: divbast-bazarr serve [bazarr arguments…] | health | version")
	os.Exit(2)
}

// runFunc runs Bazarr until it ends, as supervise.Run does.
type runFunc func(ctx context.Context, argv, env []string) (int, error)

// serve prepares dir for Bazarr and runs Bazarr's launcher with py and
// args through run, with environ less its TMPDIR and plus dir/tmp as
// TMPDIR. It returns the exit code, after one line to stderr when
// something failed.
func serve(ctx context.Context, py, dir string, args, environ []string, run runFunc, stderr io.Writer) int {
	if py == "" {
		complain(stderr, "built without the image's Python path (-ldflags -X main.python=…)")
		return 1
	}
	check := filepath.Join(dir, writeCheck)
	err := os.WriteFile(check, nil, 0o600)
	if err == nil {
		err = os.Remove(check)
	}
	if err != nil {
		complain(stderr, "%s is not writable by uid %d: %v", dir, os.Getuid(), err)
		return 1
	}
	tmp := filepath.Join(dir, "tmp")
	if err = os.MkdirAll(tmp, 0o700); err != nil {
		complain(stderr, "could not create %s: %v", tmp, err)
		return 1
	}
	env := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "TMPDIR=") {
			env = append(env, kv)
		}
	}
	env = append(env, "TMPDIR="+tmp)
	argv := append([]string{py, "-u", "/app/bazarr.py", "--config", dir, "--no-update", "--port", "8080"}, args...)
	code, err := run(ctx, argv, env)
	if err != nil {
		complain(stderr, "%v", err)
	}
	return code
}

// complain writes one line to stderr, after the command's name.
func complain(stderr io.Writer, format string, args ...any) {
	// A failed write to stderr leaves nowhere better to report it.
	_, _ = fmt.Fprintln(stderr, "divbast-bazarr:", fmt.Sprintf(format, args...))
}
