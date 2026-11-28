// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/divbast/ci/harness"
)

// Where Bazarr keeps its state, and what the suite reads there.
const (
	// configDir is Bazarr's one directory, which every test mounts a
	// volume at.
	configDir = "/config"
	// configYAML is Bazarr's settings file, which it writes at its first
	// start, with the API key in it.
	configYAML = configDir + "/config/config.yaml"
	// walFile is SQLite's write-ahead log of Bazarr's database, which a
	// clean close checkpoints and removes.
	walFile = configDir + "/db/bazarr.db-wal"
)

// fixturesDir holds the media fixtures, as `just fixtures` writes them,
// from this package's directory, each in "Ünïcode Show", a folder whose
// name is not ASCII.
const fixturesDir = "../fixtures/media"

// The paths of Bazarr's own processes, by which the suite tells them
// apart: the launcher, bazarr.py, and the child it starts and starts
// again, bazarr/main.py.
const (
	launcherScript = "/app/bazarr.py"
	childScript    = "/app/bazarr/main.py"
)

// healthEvery is how often a wait asks again.
const healthEvery = time.Second

// asRoot runs the image's Python as root, for the setup of a volume a
// test needs owned otherwise: on no network, read-only, with no new
// privileges.
var asRoot = harness.Confinement{User: "0:0", ReadOnly: true, NoNewPrivileges: true}

// upstreamHosts are the hosts Bazarr reaches out to unasked, at every
// start and on a schedule: the GitHub release list, the announcements
// feed and its fallback, and analytics. Every container here resolves
// them to loopback, so no test talks to them, and none waits on them.
var upstreamHosts = []string{
	"api.github.com", "github.com", "cdn.jsdelivr.net", "raw.githubusercontent.com", "www.google-analytics.com",
}

// noUpstream points upstreamHosts at loopback.
func noUpstream() []string {
	extra := make([]string, 0, 2*len(upstreamHosts))
	for _, h := range upstreamHosts {
		extra = append(extra, "--add-host", h+":127.0.0.1")
	}
	return extra
}

// engineLogs keeps Podman's container logs in a file of its own, k8s-file:
// journald, Podman's default, rate-limits, and a test that reads a log
// would see lines go missing.
func engineLogs(e harness.Engine) []string {
	if e.Name() == "podman" {
		return []string{"--log-driver", "k8s-file"}
	}
	return nil
}

// configVolume is a new, empty volume at /config, which the engine gives
// the image's owner of /config, uid 65532, on its first mount.
func configVolume(tb testing.TB, e harness.Engine) harness.Mount {
	tb.Helper()
	name, err := e.Volume(tb.Context(), tb, "")
	if err != nil {
		tb.Fatal(err)
	}
	return harness.Mount{Source: name, Target: configDir, Volume: true}
}

// prepare runs code, a Python program, in the image as root, on no
// network, with vol at /config: to own it, or fill it, as a test needs.
// It leaves a file there, so the engine never re-owns the volume, which it
// does to an empty one on each mount.
func prepare(tb testing.TB, e harness.Engine, image string, vol harness.Mount, code string) {
	tb.Helper()
	res, err := e.Run(tb.Context(), tb, &harness.RunSpec{
		Image:      image,
		Network:    "none",
		Confine:    asRoot,
		Mounts:     []harness.Mount{vol},
		Entrypoint: []string{venvPython},
		Args:       []string{"-I", "-c", "open('/config/.prepared', 'w').close()\n" + code},
	})
	if err != nil || res.Code != 0 {
		tb.Fatalf("preparing %s: %v, exit %d: %s", vol.Source, err, res.Code, res.Stderr)
	}
}

// bazarrSpec is a container of the image under confine, as every test
// starts Bazarr: with mounts, the health command Podman needs, the
// upstream hosts at loopback, and Podman's log kept whole.
func bazarrSpec(e harness.Engine, image string, confine harness.Confinement, mounts ...harness.Mount) harness.RunSpec {
	return harness.RunSpec{
		Image:     image,
		Confine:   confine,
		Mounts:    mounts,
		HealthCmd: healthCmd,
		Extra:     append(noUpstream(), engineLogs(e)...),
	}
}

// serveBazarr serves Bazarr from image under the contract, on mounts,
// once the shipped probe passes, and returns it with the API key Bazarr
// made, which r hides from then on.
func serveBazarr(r *redactor, e harness.Engine, image string, mounts ...harness.Mount) (s *harness.Serving, key string) {
	r.Helper()
	return serveAs(r, e, image, harness.Contract(tmpfsSize), mounts...)
}

// serveAs is serveBazarr under confine.
func serveAs(r *redactor, e harness.Engine, image string, confine harness.Confinement, mounts ...harness.Mount) (s *harness.Serving, key string) {
	r.Helper()
	s, err := e.Serve(r.Context(), r, &harness.ServeSpec{
		Run:       bazarrSpec(e, image, confine, mounts...),
		AppPort:   appPort,
		ReadyPath: pingPath,
	})
	if err != nil {
		r.Fatalf("serving %s: %v", image, err)
	}
	if err = waitHealthy(r.Context(), s.C); err != nil {
		r.Fatalf("Bazarr never became healthy: %v", err)
	}
	key, err = apiKey(r.Context(), s.C)
	if err != nil {
		r.Fatal(err)
	}
	r.hide(key)
	return s, key
}

// inPython runs code, a Python program, in c as the container's user,
// with stdin when it is not nil and args as its sys.argv[1:], and returns
// what it printed to stdout. An exit status other than 0 is an error.
func inPython(ctx context.Context, c *harness.Container, stdin, code string, args ...string) (string, error) {
	var in io.Reader
	if stdin != "" {
		in = strings.NewReader(stdin)
	}
	res, err := c.Exec(ctx, in, slices.Concat([]string{venvPython, "-I", "-c", code}, args)...)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return string(res.Stdout), fmt.Errorf("python in %s: exit status %d: %s", c, res.Code, harness.Clip(string(res.Stderr)))
	}
	return string(res.Stdout), nil
}

// readFileCode is Python that prints the file sys.argv[1] names, as it is.
const readFileCode = `import sys
sys.stdout.write(open(sys.argv[1]).read())
`

// apiKey returns the API key Bazarr made at its first start, auth.apikey
// in its config.yaml in c. An empty one is an error: no redactor would
// hide it, and no API call would pass.
func apiKey(ctx context.Context, c *harness.Container) (string, error) {
	text, err := inPython(ctx, c, "", readFileCode, configYAML)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", configYAML, err)
	}
	var settings struct {
		Auth struct {
			APIKey string `yaml:"apikey"`
		} `yaml:"auth"`
	}
	if err := yaml.Unmarshal([]byte(text), &settings); err != nil {
		return "", fmt.Errorf("reading %s: %w", configYAML, err)
	}
	if settings.Auth.APIKey == "" {
		return "", fmt.Errorf("%s holds no auth.apikey", configYAML)
	}
	return settings.Auth.APIKey, nil
}

// getAPI sends GET path to Bazarr's API on s, with the API key in the
// header Bazarr reads it from, and decodes a 200's JSON into v.
func getAPI(tb testing.TB, s *harness.Serving, key, path string, v any) {
	tb.Helper()
	resp, err := s.Get(tb.Context(), path, http.Header{"X-API-KEY": {key}})
	harness.Answers(tb, "GET "+path+" with the API key answers 200", http.StatusOK, resp, err)
	if err == nil && resp.Status == http.StatusOK && v != nil {
		if err := json.Unmarshal(resp.Body, v); err != nil {
			tb.Errorf("GET %s answered no JSON: %v: %s", path, err, harness.Clip(string(resp.Body)))
		}
	}
}

// postAPI sends form to path on Bazarr's API on s, as Bazarr's own pages
// send it, with the API key, and returns the answer.
func postAPI(tb testing.TB, s *harness.Serving, key, path string, form url.Values) (harness.Response, error) {
	tb.Helper()
	h := http.Header{"X-API-KEY": {key}, "Content-Type": {"application/x-www-form-urlencoded"}}
	return s.Do(tb.Context(), nil, http.MethodPost, path, h, []byte(form.Encode()))
}

// inHTTPCode is Python that sends one request from inside the container:
// the method and URL in sys.argv, and the body and headers as JSON on
// stdin, so that the API key never sits in a command line. It prints the
// status, a newline and the body, follows no redirect, and exits 3 when
// no answer came.
const inHTTPCode = `import json, sys, urllib.error, urllib.request
req = json.load(sys.stdin)
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None
opener = urllib.request.build_opener(NoRedirect)
data = req["body"].encode() if req["body"] else None
r = urllib.request.Request(sys.argv[2], data=data, method=sys.argv[1], headers=req["headers"])
try:
    with opener.open(r, timeout=5) as resp:
        status, body = resp.status, resp.read()
except urllib.error.HTTPError as e:
    status, body = e.code, e.read()
except OSError as e:
    print(type(e).__name__, e)
    sys.exit(3)
sys.stdout.write(f"{status}\n")
sys.stdout.write(body.decode(errors="replace"))
`

// inHTTP sends method to rawURL from inside c, with header and body, and
// returns the status and body. An error is a request that got no answer.
func inHTTP(ctx context.Context, c *harness.Container, method, rawURL string, header map[string]string, body string) (status int, answer string, err error) {
	if header == nil {
		header = map[string]string{}
	}
	req, err := json.Marshal(map[string]any{"headers": header, "body": body})
	if err != nil {
		return 0, "", err
	}
	out, err := inPython(ctx, c, string(req), inHTTPCode, method, rawURL)
	if err != nil {
		return 0, "", fmt.Errorf("%s %s from inside %s: %w: %s", method, rawURL, c, err, harness.Clip(out))
	}
	first, rest, _ := strings.Cut(out, "\n")
	status, err = strconv.Atoi(first)
	if err != nil {
		return 0, "", fmt.Errorf("%s %s from inside %s printed %q", method, rawURL, c, harness.Clip(out))
	}
	return status, rest, nil
}

// probeHealth runs the shipped probe in c, and returns its exit status and
// what it printed.
func probeHealth(ctx context.Context, c *harness.Container) (code int, out string, err error) {
	res, err := c.Exec(ctx, nil, healthCmd...)
	if err != nil {
		return -1, "", err
	}
	return res.Code, strings.TrimSpace(string(res.Stdout) + string(res.Stderr)), nil
}

// waitHealthy runs the shipped probe in c every healthEvery until it
// passes, exit 0 printing nothing, for as long as a start may take.
func waitHealthy(ctx context.Context, c *harness.Container) error {
	return harness.Poll(ctx, startPeriod, healthEvery, func(ctx context.Context) error {
		code, out, err := probeHealth(ctx, c)
		switch {
		case err != nil:
			return harness.NotYet(err)
		case code == 0 && out == "":
			return nil
		}
		return harness.NotYet(fmt.Errorf("the probe exits %d, printing %s", code, harness.Clip(out)))
	})
}

// proc is one process in a container, as /proc/<pid>/stat and
// /proc/<pid>/cmdline give it.
type proc struct {
	PID   int      `json:"pid"`
	State string   `json:"state"`
	PPID  int      `json:"ppid"`
	PGID  int      `json:"pgid"`
	Argv  []string `json:"argv"`
}

// psCode is Python that prints every process in the container but itself,
// as JSON.
const psCode = `import json, os
me = os.getpid()
out = []
for d in os.listdir("/proc"):
    if not d.isdigit() or int(d) == me:
        continue
    try:
        stat = open(f"/proc/{d}/stat").read()
        argv = open(f"/proc/{d}/cmdline", "rb").read().split(b"\0")
    except OSError:
        continue
    f = stat[stat.rindex(")") + 2:].split()
    out.append({"pid": int(d), "state": f[0], "ppid": int(f[1]), "pgid": int(f[2]),
                "argv": [a.decode(errors="replace") for a in argv if a]})
print(json.dumps(out))
`

// processes returns every process in c.
func processes(ctx context.Context, c *harness.Container) ([]proc, error) {
	out, err := inPython(ctx, c, "", psCode)
	if err != nil {
		return nil, err
	}
	var ps []proc
	if err := json.Unmarshal([]byte(out), &ps); err != nil {
		return nil, fmt.Errorf("reading the processes in %s: %w", c, err)
	}
	return ps, nil
}

// pidOf returns the PID of the one process in c that runs script, and an
// error unless exactly one does.
func pidOf(ctx context.Context, c *harness.Container, script string) (int, error) {
	ps, err := processes(ctx, c)
	if err != nil {
		return 0, err
	}
	var pids []int
	for i := range ps {
		if slices.Contains(ps[i].Argv, script) && ps[i].State != "Z" {
			pids = append(pids, ps[i].PID)
		}
	}
	if len(pids) != 1 {
		return 0, fmt.Errorf("%d processes in %s run %s: %v", len(pids), c, script, pids)
	}
	return pids[0], nil
}

// pid1Argv returns PID 1's argv in c.
func pid1Argv(ctx context.Context, c *harness.Container) (string, error) {
	ps, err := processes(ctx, c)
	if err != nil {
		return "", err
	}
	for i := range ps {
		if ps[i].PID == 1 {
			return strings.Join(ps[i].Argv, " "), nil
		}
	}
	return "", fmt.Errorf("%s has no PID 1", c)
}

// envCode is Python that prints the value of the variable sys.argv[2] in
// the environment of the process sys.argv[1], and "unset" when it has
// none. It prints no other variable.
const envCode = `import sys
data = open(f"/proc/{sys.argv[1]}/environ", "rb").read()
key = sys.argv[2].encode() + b"="
vals = [e[len(key):].decode(errors="replace") for e in data.split(b"\0") if e.startswith(key)]
print(vals[-1] if vals else "unset")
`

// envOf returns the variable name in the environment of the process pid
// in c.
func envOf(ctx context.Context, c *harness.Container, pid int, name string) (string, error) {
	out, err := inPython(ctx, c, "", envCode, strconv.Itoa(pid), name)
	return strings.TrimSpace(out), err
}

// engineState is what the engine records of a container's process and
// its restarts, which harness.Inspect does not read.
type engineState struct {
	StartedAt, FinishedAt time.Time
	RestartCount          int
}

// stateOf returns what e records of c now.
func stateOf(ctx context.Context, e harness.Engine, c *harness.Container) (engineState, error) {
	out, err := exec.CommandContext(ctx, e.Name(), "inspect", "--format", //nolint:gosec // G204: the engine and the container are the harness's own
		"{{json .State.StartedAt}} {{json .State.FinishedAt}} {{.RestartCount}}", c.ID).Output()
	if err != nil {
		return engineState{}, fmt.Errorf("%s inspect %s: %w", e.Name(), c, err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 {
		return engineState{}, fmt.Errorf("%s inspect %s printed %q", e.Name(), c, out)
	}
	var st engineState
	if jerr := errors.Join(json.Unmarshal([]byte(f[0]), &st.StartedAt), json.Unmarshal([]byte(f[1]), &st.FinishedAt)); jerr != nil {
		return engineState{}, fmt.Errorf("reading the state of %s: %w", c, jerr)
	}
	if st.RestartCount, err = strconv.Atoi(f[2]); err != nil {
		return engineState{}, fmt.Errorf("reading the restart count of %s: %w", c, err)
	}
	return st, nil
}

// stop stops c as a user does, with <engine> stop -t 10, and returns the
// container's exit status, and how long PID 1 took to exit: from just
// before the stop command to the time the engine records for PID 1's exit.
//
// That is not how long the stop command takes. After PID 1 has exited,
// the engine still unmounts the container's files and removes its
// network, and only then does the command return; with many containers
// starting and stopping at once, as in this suite, that is the engine's
// time, not the image's, so it does not count. stop logs how long the
// command took all the same.
//
// The stop's start is read from this host's clock and the exit from the
// engine's. The two are one when the engine runs on this host, and can
// drift apart when it runs in a VM. A recorded exit outside the stop
// command's own run, on this host's clock, cannot be true, so it fails,
// rather than give a wrong time.
func stop(tb testing.TB, e harness.Engine, c *harness.Container) (took time.Duration, code int) {
	tb.Helper()
	start := time.Now()
	out, err := exec.CommandContext(tb.Context(), e.Name(), "stop", "-t", "10", c.ID).CombinedOutput() //nolint:gosec // G204: the engine and the container are the harness's own
	command := time.Since(start)
	if err != nil {
		tb.Fatalf("%s stop %s: %v: %s", e.Name(), c, err, out)
	}
	code, err = c.WaitExit(tb.Context(), time.Second)
	if err != nil {
		tb.Fatal(err)
	}
	st, err := stateOf(tb.Context(), e, c)
	if err != nil {
		tb.Fatal(err)
	}
	if !st.FinishedAt.After(st.StartedAt) {
		tb.Fatalf("%s records no exit for %s after its start: started %s, finished %s", e.Name(), c, st.StartedAt, st.FinishedAt)
	}
	if err := exitWithin(e.Name(), start, command, st.FinishedAt); err != nil {
		tb.Fatal(err)
	}
	took = st.FinishedAt.Sub(start)
	tb.Logf("%s stop %s: PID 1 exited %s after the stop began, with status %d; the command took %s", e.Name(), c, took, code, command)
	return took, code
}

// exitWithin is nil when exited, the exit engine records, falls in the
// stop command's run, from start for command on this host's clock, as it
// must when the two clocks agree.
func exitWithin(engine string, start time.Time, command time.Duration, exited time.Time) error {
	if end := start.Add(command); exited.Before(start) || exited.After(end) {
		return fmt.Errorf("%s records PID 1's exit at %s, outside the stop command's run, from %s to %s on this host's clock: the engine's clock and this host's disagree, so the time to PID 1's exit cannot be read",
			engine, exited.UTC().Format(time.RFC3339Nano), start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// startAgain starts c again after it stopped, as <engine> start does, in
// the same container with the same volume.
func startAgain(tb testing.TB, e harness.Engine, c *harness.Container) {
	tb.Helper()
	out, err := exec.CommandContext(tb.Context(), e.Name(), "start", c.ID).CombinedOutput() //nolint:gosec // G204: the engine and the container are the harness's own
	if err != nil {
		tb.Fatalf("%s start %s: %v: %s", e.Name(), c, err, out)
	}
}

// walCode is Python that prints the size of the file sys.argv[1], and
// "absent" when there is none.
const walCode = `import os, sys
try:
    print(os.stat(sys.argv[1]).st_size)
except FileNotFoundError:
    print("absent")
`

// walLeft returns what is left of Bazarr's write-ahead log in vol, read
// by the image's own user from a container of its own, with vol mounted
// read-only, while Bazarr is stopped: "absent", or its size in bytes.
func walLeft(tb testing.TB, e harness.Engine, image string, vol harness.Mount) string {
	tb.Helper()
	ro := vol
	ro.ReadOnly = true
	res, err := e.Run(tb.Context(), tb, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize), Mounts: []harness.Mount{ro},
		Entrypoint: []string{venvPython}, Args: []string{"-I", "-c", walCode, walFile},
	})
	if err != nil || res.Code != 0 {
		tb.Fatalf("reading %s: %v, exit %d: %s", walFile, err, res.Code, res.Stderr)
	}
	return strings.TrimSpace(string(res.Stdout))
}

// imageVersion is Bazarr's version as the Containerfile pins it, and
// imagePython the Python of the runtime image it pins: what Bazarr must
// report.
func imageVersion(tb testing.TB) (bazarr, python string) {
	tb.Helper()
	data, err := os.ReadFile("../../Containerfile")
	if err != nil {
		tb.Fatal(err)
	}
	v := regexp.MustCompile(`(?m)^ARG BAZARR_VERSION=(\S+)$`).FindSubmatch(data)
	p := regexp.MustCompile(`(?m)^ARG RUNTIME_IMAGE=dhi\.io/python:(3\.\d+\.\d+)-`).FindSubmatch(data)
	if v == nil || p == nil {
		tb.Fatal("the Containerfile has no ARG BAZARR_VERSION= line, or no ARG RUNTIME_IMAGE= line naming DHI's Python")
	}
	return string(v[1]), string(p[1])
}

// lines are text's lines that are not empty.
func lines(text string) []string {
	return slices.DeleteFunc(strings.Split(text, "\n"), func(s string) bool { return strings.TrimSpace(s) == "" })
}

// none is what a check shows for an empty list.
func none(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

// errString is err's message, and "" for none.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
