// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divbast/bazarr-oci-image/internal/supervise"
	"github.com/divbast/ci/harness"
)

// stops is how many times TestDockerStop stops Bazarr and starts it
// again: the count the stop bound is measured over, on every run.
const stops = 20

// launcherPoll is how often Bazarr's launcher looks for its child's stop
// and restart files (bazarr.py's main loop).
const launcherPoll = 5 * time.Second

// TestDockerStop stops a healthy Bazarr as a user does, with <engine>
// stop, stops times over, on one /config: each time PID 1 exits 0 within
// supervise.StopBound, Bazarr's database is closed cleanly, its
// write-ahead log checkpointed and gone or empty, and the next start, in
// the same container, is healthy again. The stops come at points spread
// across the launcher's 5 s cycle. The slowest stop, and the slowest
// start, are logged: the measures StopBound and the start period are set
// from.
//
// It stops Bazarr only once healthy. A stop during the start, before
// Bazarr's child has set up its own SIGINT handler, ends the child with a
// KeyboardInterrupt and no stop file, so upstream's launcher exits 150,
// its code for a child that ended unexpectedly, and so does the image:
// that is upstream's behaviour, and nothing here holds it to 0.
func TestDockerStop(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	vol := configVolume(tb, e)
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
	begun := time.Now()
	c, err := e.Start(tb.Context(), tb, &spec)
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	var slowestStop, slowestStart time.Duration
	for i := 1; i <= stops; i++ {
		if err = waitHealthy(tb.Context(), c); err != nil {
			tb.Fatalf("start %d: Bazarr never became healthy: %v", i, err)
		}
		slowestStart = max(slowestStart, time.Since(begun))
		if i == 1 {
			key, kerr := apiKey(tb.Context(), c)
			if kerr != nil {
				tb.Fatal(kerr)
			}
			tb.hide(key)
		}
		// Bazarr's launcher looks for the child's stop file every 5 s, so
		// how long a stop takes hangs on where in that cycle it comes:
		// each stop comes a further 250 ms after the start than the one
		// before, so that the stops spread across the whole cycle
		if err = harness.Pause(tb.Context(), time.Duration(i-1)*launcherPoll/stops); err != nil {
			tb.Fatal(err)
		}
		took, code := stop(tb, e, c)
		slowestStop = max(slowestStop, took)
		harness.Equal(checks, fmt.Sprintf("stop %d: the container exits 0", i), 0, code)
		checks.True(fmt.Sprintf("stop %d: PID 1 exits within %s of the stop", i, supervise.StopBound), took < supervise.StopBound, took.String())
		wal := walLeft(tb, e, image, vol)
		checks.True(fmt.Sprintf("stop %d: Bazarr's write-ahead log is gone or empty", i), wal == "absent" || wal == "0", wal+" bytes")
		if tb.Failed() {
			return
		}
		begun = time.Now()
		startAgain(tb, e, c)
	}
	if err = waitHealthy(tb.Context(), c); err != nil {
		tb.Fatalf("the start after the last stop: Bazarr never became healthy: %v", err)
	}
	slowestStart = max(slowestStart, time.Since(begun))
	tb.Logf("%s, %d stops: the slowest took %s to PID 1's exit; the slowest of %d starts took %s to healthy",
		e.Name(), stops, slowestStop, stops+1, slowestStart)
}

// waitNewPID waits until the one process in c that runs script is not
// old, for as long as a start may take, and returns it.
func waitNewPID(ctx context.Context, c *harness.Container, script string, old int) (int, error) {
	pid := 0
	err := harness.Poll(ctx, startPeriod, healthEvery, func(ctx context.Context) error {
		got, err := pidOf(ctx, c, script)
		switch {
		case err != nil:
			return harness.NotYet(err)
		case got == old:
			return harness.NotYet(fmt.Errorf("%s is still PID %d", script, old))
		}
		pid = got
		return nil
	})
	return pid, err
}

// systemAction posts action to Bazarr's system API, as the UI's Restart
// and Shutdown buttons do. Bazarr acts before it answers, and exits as it
// does, so the answer may never come: what came back is returned, and not
// asserted.
func systemAction(tb testing.TB, s *harness.Serving, key, action string) string {
	tb.Helper()
	resp, err := postAPI(tb, s, key, "/api/system", url.Values{"action": {action}})
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%d %s", resp.Status, harness.Clip(string(resp.Body)))
}

// TestUIRestart is the UI's Restart: Bazarr's child writes its restart
// file and exits, and its launcher starts a new child. PID 1 stays the
// image's command, the launcher keeps its PID, the child's changes, the
// engine never restarted the container, and Bazarr is healthy again.
func TestUIRestart(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	ctx := tb.Context()
	s, key := serveBazarr(tb, e, image, configVolume(tb, e))
	before, err := stateOf(ctx, e, s.C)
	if err != nil {
		tb.Fatal(err)
	}
	launcher, err := pidOf(ctx, s.C, launcherScript)
	if err != nil {
		tb.Fatal(err)
	}
	child, err := pidOf(ctx, s.C, childScript)
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)

	tb.Logf("POST /api/system action=restart: %s", systemAction(tb, s, key, "restart"))
	pid, err := waitNewPID(ctx, s.C, childScript, child)
	checks.True("Bazarr's launcher starts a new child", err == nil, fmt.Sprintf("PID %d, then %d: %v", child, pid, err))
	err = waitHealthy(ctx, s.C)
	checks.True("Bazarr is healthy again", err == nil, errString(err))
	got, err := pidOf(ctx, s.C, launcherScript)
	checks.True("the launcher keeps its PID", err == nil && got == launcher, fmt.Sprintf("PID %d, then %d: %v", launcher, got, err))
	argv, err := pid1Argv(ctx, s.C)
	checks.True("PID 1 is still the image's command", err == nil && argv == strings.Join(serverArgv, " "), argv+errString(err))
	after, err := stateOf(ctx, e, s.C)
	if err != nil {
		tb.Fatal(err)
	}
	harness.Equal(checks, "the engine never restarted the container", before.StartedAt, after.StartedAt)
	harness.Equal(checks, "the engine counts no restart", 0, after.RestartCount)
	harness.LogContains(tb, s.C, "the launcher says Bazarr is restarting", "Bazarr is restarting...")
}

// shutdownWithin bounds the UI's Shutdown: the child closes its database
// and web server and exits at once, and the launcher looks for its stop
// file every 5 s.
const shutdownWithin = 30 * time.Second

// TestUIShutdown is the UI's Shutdown, which calls Bazarr's
// stop_bazarr(EXIT_NORMAL) (api/system/system.py, then app/server.py's
// shutdown): the child writes 0 to its stop file and exits, its launcher
// reads the stop file and exits with that code, and PID 1, which began no
// stop, exits with the launcher's code: the container exits 0, by
// itself, and the engine does not start it again.
func TestUIShutdown(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	s, key := serveBazarr(tb, e, image, configVolume(tb, e))
	checks := harness.NewChecks(tb)
	tb.Logf("POST /api/system action=shutdown: %s", systemAction(tb, s, key, "shutdown"))
	code, err := s.C.WaitExit(tb.Context(), shutdownWithin)
	if err != nil {
		tb.Fatalf("the container did not exit within %s of the shutdown: %v", shutdownWithin, err)
	}
	harness.Equal(checks, "the container exits with the code of Bazarr's stop file, 0", 0, code)
	harness.LogContains(tb, s.C, "the launcher exits with the stop file's code", "Bazarr exited with status code 0.")
	st, err := stateOf(tb.Context(), e, s.C)
	if err != nil {
		tb.Fatal(err)
	}
	harness.Equal(checks, "the engine does not start it again", 0, st.RestartCount)
}

// writableRoot is the contract less its read-only root and its /tmp: a
// container whose own filesystem takes every write, so the engine's diff
// shows anything written outside the volume.
var writableRoot = harness.Confinement{User: "65532:65532", CapDropAll: true, NoNewPrivileges: true}

// diffOf returns the paths the engine's diff lists for c, each as
// "<kind> <path>": what c changed in its own filesystem, outside its
// mounts.
func diffOf(tb testing.TB, e harness.Engine, c *harness.Container) []string {
	tb.Helper()
	out, err := exec.CommandContext(tb.Context(), e.Name(), "diff", c.ID).Output() //nolint:gosec // G204: the engine and the container are the harness's own
	if err != nil {
		tb.Fatalf("%s diff %s: %v", e.Name(), c, err)
	}
	return lines(string(out))
}

// task is one of Bazarr's scheduled tasks, as its tasks API lists it.
type task struct {
	ID      string `json:"job_id"`
	Running bool   `json:"job_running"`
}

// runTasks runs every task Bazarr lists, as the UI's Tasks page does,
// and waits until none is running.
func runTasks(tb testing.TB, s *harness.Serving, key string) {
	tb.Helper()
	var list struct {
		Data []task `json:"data"`
	}
	getAPI(tb, s, key, "/api/system/tasks", &list)
	if len(list.Data) == 0 {
		tb.Fatal("Bazarr lists no task")
	}
	for _, tk := range list.Data {
		resp, err := postAPI(tb, s, key, "/api/system/tasks", url.Values{"taskid": {tk.ID}})
		harness.Answers(tb, "running the task "+tk.ID+" answers 204", http.StatusNoContent, resp, err)
	}
	err := harness.Poll(tb.Context(), time.Minute, healthEvery, func(ctx context.Context) error {
		resp, err := s.Get(ctx, "/api/system/tasks", http.Header{"X-API-KEY": {key}})
		if err != nil {
			return harness.NotYet(err)
		}
		var now struct {
			Data []task `json:"data"`
		}
		if err := json.Unmarshal(resp.Body, &now); err != nil {
			return harness.NotYet(err)
		}
		if i := slices.IndexFunc(now.Data, func(tk task) bool { return tk.Running }); i >= 0 {
			return harness.NotYet(errors.New(now.Data[i].ID + " is still running"))
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("Bazarr's tasks never finished: %v", err)
	}
}

// TestNoWritesOutsideConfig runs Bazarr on a root it could write, with no
// tmpfs: once through its first start, every task it lists, which syncs
// its release list and announcements, checks its health, backs up its
// database and cleans its cache, and the UI's Shutdown. The engine's diff
// of that container then lists nothing outside /config beyond what it
// lists for a container of the same image and flags, as Serve starts
// Bazarr's, on a network of its own with 8080 published, that only
// printed the version: what the engine itself writes. While Bazarr runs,
// its launcher and its child have TMPDIR at /config/tmp, where the
// temporary files its libraries write go, and XDG_CACHE_HOME at
// /config/cache, where stevedore caches the entry points it finds.
func TestNoWritesOutsideConfig(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)

	// The flags Serve gives Bazarr's container below: a network of its
	// own, 8080 published on loopback, and the probe volume, whose mount
	// point the engine makes. Only the command differs
	network, err := e.Network(tb.Context(), tb, "", "", false)
	if err != nil {
		tb.Fatal(err)
	}
	bspec := bazarrSpec(e, image, writableRoot, configVolume(tb, e))
	bspec.Network, bspec.Publish = network, []string{fmt.Sprintf("127.0.0.1::%d", appPort)}
	bspec.Probe = &harness.ProbeSpec{}
	bspec.Entrypoint, bspec.Args = []string{binary}, []string{"version"}
	baseline, err := e.Start(tb.Context(), tb, &bspec)
	if err != nil {
		tb.Fatal(err)
	}
	if code, werr := baseline.WaitExit(tb.Context(), time.Minute); werr != nil || code != 0 {
		tb.Fatalf("%s version: exit %d: %v", binary, code, werr)
	}
	engineOwn := diffOf(tb, e, baseline)

	s, key := serveAs(tb, e, image, writableRoot, configVolume(tb, e))
	checks := harness.NewChecks(tb)
	for _, script := range []string{launcherScript, childScript} {
		pid, perr := pidOf(tb.Context(), s.C, script)
		if perr != nil {
			tb.Fatal(perr)
		}
		for name, want := range map[string]string{"TMPDIR": configDir + "/tmp", "XDG_CACHE_HOME": configDir + "/cache"} {
			got, eerr := envOf(tb.Context(), s.C, pid, name)
			checks.True(script+" has "+name+" at "+want, eerr == nil && got == want, got+errString(eerr))
		}
	}
	runTasks(tb, s, key)
	tb.Logf("POST /api/system action=shutdown: %s", systemAction(tb, s, key, "shutdown"))
	if code, werr := s.C.WaitExit(tb.Context(), shutdownWithin); werr != nil || code != 0 {
		tb.Fatalf("Bazarr's shutdown: exit %d: %v", code, werr)
	}
	var outside []string
	for _, l := range diffOf(tb, e, s.C) {
		p := l[strings.IndexByte(l, ' ')+1:]
		if p != configDir && !strings.HasPrefix(p, configDir+"/") && !slices.Contains(engineOwn, l) {
			outside = append(outside, l)
		}
	}
	harness.Equal(checks, "what Bazarr wrote outside /config", "none", none(outside))
	tb.Logf("%s diff of a container that only printed the version: %s", e.Name(), none(engineOwn))
}

// The four changes the build makes, in the order it applies them: three
// to Bazarr's own code, and one to a bundled library's code, knowit's.
const (
	mainWaitPatch       = "../../build/patches/main-wait.patch"
	stopJobsPatch       = "../../build/patches/stop-jobs.patch"
	knowitVersionPatch  = "../../build/patches/knowit-version.patch"
	configHostnamePatch = "../../build/patches/config-hostname.patch"
)

// patchSBOMCode is Python that prints Bazarr's bazarr/main.py, a NUL,
// its bazarr/app/server.py, a NUL, its bundled
// libs/knowit/providers/mediainfo.py, a NUL, its bazarr/app/config.py, a
// NUL, then the patches the image's declared SBOM records in Bazarr's
// pedigree, and its commit.
const patchSBOMCode = `import json, sys
sys.stdout.write(open("/app/bazarr/main.py").read())
sys.stdout.write("\0")
sys.stdout.write(open("/app/bazarr/app/server.py").read())
sys.stdout.write("\0")
sys.stdout.write(open("/app/libs/knowit/providers/mediainfo.py").read())
sys.stdout.write("\0")
sys.stdout.write(open("/app/bazarr/app/config.py").read())
sys.stdout.write("\0")
c = [c for c in json.load(open("/usr/local/share/divbast/sbom.cdx.json"))["components"] if c["name"] == "bazarr"]
p = c[0]["pedigree"] if len(c) == 1 else {}
sys.stdout.write(json.dumps({"version": c[0]["version"] if c else "", "patches": [x["diff"]["text"]["content"] for x in p.get("patches", [])], "commits": [x["uid"] for x in p.get("commits", [])]}))
`

// patched is what patchSBOMCode reads in the image.
type patched struct {
	main, server, knowit, config string
	sbom                         struct {
		Version string
		Patches []string
		Commits []string
	}
}

// readPatched runs patchSBOMCode in the image.
func readPatched(t *testing.T) patched {
	t.Helper()
	e, image := underTest(t)
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: []string{"-I", "-c", patchSBOMCode},
	})
	if err != nil || res.Code != 0 {
		t.Fatalf("reading main.py, server.py, knowit's mediainfo.py and the SBOM: %v, exit %d: %s", err, res.Code, res.Stderr)
	}
	parts := strings.SplitN(string(res.Stdout), "\x00", 5)
	if len(parts) != 5 {
		t.Fatalf("patchSBOMCode printed %d parts", len(parts))
	}
	got := patched{main: parts[0], server: parts[1], knowit: parts[2], config: parts[3]}
	if err = json.Unmarshal([]byte(parts[4]), &got.sbom); err != nil {
		t.Fatalf("the SBOM's Bazarr is no JSON: %v: %s", err, harness.Clip(parts[4]))
	}
	return got
}

// readPatch returns the patch at path, and the new side of each of its
// hunks: every context line and added line, in order, as the patched
// file holds them.
func readPatch(t *testing.T, path string) (patch string, hunks []string) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is one of the four patch constants, this repository's own files
	if err != nil {
		t.Fatal(err)
	}
	var cur []string
	in := false
	for l := range strings.SplitSeq(string(data), "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			if in {
				hunks = append(hunks, strings.Join(cur, "\n"))
			}
			in, cur = true, make([]string, 0, 2)
		case !in, strings.HasPrefix(l, "-"):
		case strings.HasPrefix(l, "+"), strings.HasPrefix(l, " "):
			cur = append(cur, l[1:])
		case l == "":
			cur = append(cur, "")
		}
	}
	if in {
		hunks = append(hunks, strings.TrimRight(strings.Join(cur, "\n"), "\n"))
	}
	return string(data), hunks
}

// TestShutdownWaitPatched checks that bazarr/main.py in the image ends
// with what build/patches/main-wait.patch adds, after upstream's last
// line, which TestUIRestart and TestUIShutdown need; and that the SBOM the
// image declares records, in Bazarr's pedigree, the commit and version
// the Containerfile pins, and the four changes the build makes,
// main-wait.patch, stop-jobs.patch, knowit-version.patch and
// config-hostname.patch, each whole, in that order.
func TestShutdownWaitPatched(t *testing.T) {
	t.Parallel()
	got := readPatched(t)
	patch, _ := readPatch(t, mainWaitPatch)
	stopJobs, _ := readPatch(t, stopJobsPatch)
	knowitVersion, _ := readPatch(t, knowitVersionPatch)
	configHostname, _ := readPatch(t, configHostnamePatch)
	var added []string
	for l := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
			added = append(added, l[1:])
		}
	}
	checks := harness.NewChecks(t)
	checks.True("the patch adds lines", len(added) > 3, strings.Join(added, "\n"))
	want := "    webserver.start()\n" + strings.Join(added, "\n") + "\n"
	checks.True("bazarr/main.py ends with upstream's last line, then the patch's", strings.HasSuffix(got.main, want), harness.Clip(got.main[max(0, len(got.main)-len(want)-40):]))
	data, err := os.ReadFile("../../Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	commit := regexp.MustCompile(`(?m)^ARG BAZARR_COMMIT=([0-9a-f]{40})$`).FindSubmatch(data)
	if commit == nil {
		t.Fatal("the Containerfile has no ARG BAZARR_COMMIT= line")
	}
	bazarr, _ := imageVersion(t)
	harness.Equal(checks, "the SBOM's Bazarr is the version the Containerfile pins", bazarr, got.sbom.Version)
	harness.Equal(checks, "its pedigree names the commit the Containerfile pins", string(commit[1]), strings.Join(got.sbom.Commits, " "))
	checks.True("its pedigree records main-wait.patch, stop-jobs.patch, knowit-version.patch, then config-hostname.patch, each whole, and nothing else",
		slices.Equal(got.sbom.Patches, []string{patch, stopJobs, knowitVersion, configHostname}),
		fmt.Sprintf("%d patches", len(got.sbom.Patches)))
}

// TestStopJobsPatched checks that bazarr/app/server.py in the image holds
// each hunk of build/patches/stop-jobs.patch as the patch leaves it, its
// context and added lines together: the change TestStopDuringSync needs.
func TestStopJobsPatched(t *testing.T) {
	t.Parallel()
	got := readPatched(t)
	_, hunks := readPatch(t, stopJobsPatch)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "stop-jobs.patch has two hunks", 2, len(hunks))
	for i, h := range hunks {
		checks.True(fmt.Sprintf("bazarr/app/server.py holds hunk %d as the patch leaves it", i+1), strings.Contains(got.server, h), h)
	}
	checks.True("the interrupt handler waits for jobs before it shuts Bazarr down",
		strings.Contains(got.server, "            stop_jobs(JOBS_STOP_WAIT)\n            self.shutdown(EXIT_INTERRUPT)\n"), "")
}

// TestKnowitVersionPatched checks that the bundled
// libs/knowit/providers/mediainfo.py in the image holds the hunk of
// build/patches/knowit-version.patch as the patch leaves it, and no
// longer asks MediaInfoLib for its version with no handle: the change
// TestConcurrentFirstAnalyses needs.
func TestKnowitVersionPatched(t *testing.T) {
	t.Parallel()
	got := readPatched(t)
	_, hunks := readPatch(t, knowitVersionPatch)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "knowit-version.patch has one hunk", 1, len(hunks))
	for i, h := range hunks {
		checks.True(fmt.Sprintf("knowit's mediainfo.py holds hunk %d as the patch leaves it", i+1), strings.Contains(got.knowit, h), h)
	}
	checks.True("knowit no longer asks for the version with no handle",
		!strings.Contains(got.knowit, `lib.MediaInfo_Option(None, "Info_Version", "")`), "")
}

// TestConfigHostnamePatched checks that bazarr/app/config.py in the image
// holds each hunk of build/patches/config-hostname.patch as the patch
// leaves it: the change TestHostnameStaysString needs.
func TestConfigHostnamePatched(t *testing.T) {
	t.Parallel()
	got := readPatched(t)
	_, hunks := readPatch(t, configHostnamePatch)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "config-hostname.patch has three hunks", 3, len(hunks))
	for i, h := range hunks {
		checks.True(fmt.Sprintf("bazarr/app/config.py holds hunk %d as the patch leaves it", i+1), strings.Contains(got.config, h), h)
	}
}
