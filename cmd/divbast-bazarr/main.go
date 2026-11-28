// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Command divbast-bazarr is the image's PID 1, which runs Bazarr's own
// launcher, and its health check and version.
//
// Usage:
//
//	divbast-bazarr serve [bazarr arguments…]  run Bazarr, and stop it when told
//	divbast-bazarr health                     check Bazarr answers, on every address
//	divbast-bazarr version                    print the version
//
// serve checks it can write /config, and each of the files and folders
// in it that Bazarr writes, where they already exist; creates /config/tmp,
// which TMPDIR names for Bazarr, and empties it of what a run that was
// killed left there; creates /config/cache, which XDG_CACHE_HOME names, so
// that what Bazarr's libraries cache there, such as stevedore's entry
// points, stays in /config; and runs upstream's launcher unchanged:
//
//	<python> -u /app/bazarr.py --config /config --no-update --port 8080 [bazarr arguments…]
//
// with the image's Python, as the build found it. A SIGTERM or SIGINT it
// gets becomes one SIGINT to Bazarr's process group, which Bazarr stops
// cleanly on; such a stop exits 0. When Bazarr ends on its own, serve
// exits with its launcher's code. It writes none of Bazarr's settings.
//
// health prints nothing when Bazarr answers GET <base URL>/api/system/ping
// with 200 and the JSON object {"status":"OK"}, however it is spaced, and
// listens on 8080 on every address, and
// one "config: <reason>", "ping: <reason>" or "listen: <reason>" line when
// it does not. The base URL is Bazarr's own, from its config.yaml.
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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/divbast/bazarr-oci-image/internal/bazarrconfig"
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

// writeCheck names the file serve creates and removes in /config, to
// learn whether Bazarr can write there before Bazarr finds out halfway
// through its start. CreateTemp puts a random part where the * is, and
// creates the file only if no file has that name, so a check file another
// user left behind can never make a writable /config look unwritable.
const writeCheck = ".divbast-write-check-*"

// written are the files and folders in /config that Bazarr writes, in
// the order it first writes them: its settings, its database, which
// SQLite keeps in three files, its log, and the folders of its backups,
// its libraries' cache, its restores and its temporary files. A /config
// carried over from another image can be uid 65532's at its top, and
// these another user's, and Bazarr would then start, and stop seconds
// later on the first it cannot write, with a Python traceback; and stop
// again at each restart.
var written = []string{
	"config", "config/config.yaml",
	"db", "db/bazarr.db", "db/bazarr.db-wal", "db/bazarr.db-shm",
	"log", "log/bazarr.log",
	"backup", "cache", "restore", "tmp",
}

// The modes access(2) checks, as Linux and macOS number them.
const (
	mayWrite = 0o2
	mayEnter = 0o1
)

// within bounds health's one exchange, inside the HEALTHCHECK's timeout.
const within = 4 * time.Second

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch cmd, args := os.Args[1], os.Args[2:]; {
	case cmd == "serve":
		os.Exit(serve(context.Background(), python, configDir, args, os.Environ(), supervise.Run, os.Stderr))
	case cmd == "health" && len(args) == 0:
		os.Exit(health(context.Background(), configDir, os.Stderr))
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
// args through run, with environ less its TMPDIR and XDG_CACHE_HOME, and
// plus dir/tmp as TMPDIR and dir/cache as XDG_CACHE_HOME. It returns the
// exit code, after one line to stderr when something failed.
func serve(ctx context.Context, py, dir string, args, environ []string, run runFunc, stderr io.Writer) int {
	if py == "" {
		complain(stderr, "built without the image's Python path (-ldflags -X main.python=…)")
		return 1
	}
	err := writable(dir)
	if err != nil {
		complain(stderr, "%s is not writable by uid %d: %v", dir, os.Getuid(), err)
		return 1
	}
	path, err := foreign(dir)
	if err != nil {
		complain(stderr, "%s cannot be written by uid %d (%v). %s", path, os.Getuid(), err, giveAll(dir))
		return 1
	}
	tmp, cache := filepath.Join(dir, "tmp"), filepath.Join(dir, "cache")
	if err = unlink(tmp); err != nil {
		complain(stderr, "could not replace %s with a folder: %v. %s", tmp, err, giveAll(dir))
		return 1
	}
	for _, d := range []string{tmp, cache} {
		if err = os.MkdirAll(d, 0o700); err != nil {
			complain(stderr, "could not create %s: %v", d, err)
			return 1
		}
	}
	if err = empty(tmp); err != nil {
		complain(stderr, "could not empty %s: %v. %s", tmp, err, giveAll(dir))
		return 1
	}
	env := make([]string, 0, len(environ)+2)
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "TMPDIR=") && !strings.HasPrefix(kv, "XDG_CACHE_HOME=") {
			env = append(env, kv)
		}
	}
	env = append(env, "TMPDIR="+tmp, "XDG_CACHE_HOME="+cache)
	argv := append([]string{py, "-u", "/app/bazarr.py", "--config", dir, "--no-update", "--port", "8080"}, args...)
	code, err := run(ctx, argv, env)
	if err != nil {
		complain(stderr, "%v", err)
	}
	return code
}

// writable creates a file in dir no other has the name of, and removes
// it.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, writeCheck)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name()) // the close's error says more
		return err
	}
	return os.Remove(f.Name())
}

// foreign returns the first of written, in dir, that exists and that
// this user cannot write, or, for a folder, cannot write or enter, with
// what access(2) said of it. It follows a link on purpose: it only reads,
// and so judges the place Bazarr would write to, as a log/ linked to a
// folder on another volume, which passes when that folder is this user's
// to write, and is refused, named by its path in dir, when it is not.
func foreign(dir string) (string, error) {
	for _, name := range written {
		path := filepath.Join(dir, name)
		fi, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // Bazarr makes it
		}
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
			return path, pe.Err
		}
		if err != nil {
			return path, err
		}
		mode := uint32(mayWrite)
		if fi.IsDir() {
			mode |= mayEnter
		}
		if err := syscall.Access(path, mode); err != nil {
			return path, err
		}
	}
	return "", nil
}

// giveAll says what to do when something in dir is not this user's to
// write.
func giveAll(dir string) string {
	uid, gid := os.Getuid(), os.Getgid()
	return fmt.Sprintf("Bazarr writes everything in %s, so give it, and everything in it, to uid %d: "+
		"chown -R %d:%d <dir> as root, for the folder <dir> mounted there", dir, uid, uid, gid)
}

// unlink removes what is at path when it is not a real folder: a link,
// which is removed itself, never what it leads to, or a file. MkdirAll
// then makes a real folder there, and empty never empties a folder
// outside /config through a link.
func unlink(path string) error {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // MkdirAll makes it
	case err != nil:
		return err
	case fi.IsDir():
		return nil
	}
	return os.Remove(path)
}

// empty removes everything in dir, a real folder, and keeps dir. A link
// in it is removed, never followed.
func empty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// health checks Bazarr, which keeps its state in dir, as package probe
// does, at the base URL its config.yaml gives.
func health(ctx context.Context, dir string, stderr io.Writer) int {
	base, err := bazarrconfig.BaseURL(dir)
	if err != nil {
		// A failed write to stderr leaves nowhere better to report it.
		_, _ = fmt.Fprintln(stderr, "config:", err)
		return 1
	}
	return probe.Probe(ctx, probe.Options{
		Origin: "http://127.0.0.1:8080", BaseURL: base, Within: within, Port: 8080, Proc: "/proc",
	}, stderr)
}

// complain writes one line to stderr, after the command's name.
func complain(stderr io.Writer, format string, args ...any) {
	// A failed write to stderr leaves nowhere better to report it.
	_, _ = fmt.Fprintln(stderr, "divbast-bazarr:", fmt.Sprintf(format, args...))
}
