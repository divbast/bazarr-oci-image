// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/divbast/bazarr-oci-image/internal/supervise"
	"github.com/divbast/ci/harness"
)

// The subtitles a sync works on: offset.srt, the English cues each 2.0 s
// late, copied beside the episode's video under the name Bazarr gives an
// English subtitle there.
const (
	offsetSrt    = showDir + "/offset.srt"
	shiftedBy    = 2.0
	syncedWithin = 0.3
)

// syncedSrt is where the sync's subtitles sit, and where Bazarr writes
// what it synced, in place.
var syncedSrt = beside("en", "srt")

// webrtcvadModule is the compiled module webrtcvad loads, which a process
// that used webrtcvad has mapped.
var webrtcvadModule = regexp.MustCompile(`/_webrtcvad\.[^/]*\.so$`)

// copyCode is Python that copies the file sys.argv[1] to each of the paths
// after it.
const copyCode = `import shutil, sys
for p in sys.argv[2:]:
    shutil.copyfile(sys.argv[1], p)
`

// indexSubtitles copies offset.srt to each of paths, then has Bazarr index
// them, as it does after a library scan, and waits until its API lists them
// all for the episode: since 1.6.3 the subtitles API refuses a file Bazarr
// has not indexed.
func (l *library) indexSubtitles(paths []string) {
	l.tb.Helper()
	if _, err := inPython(l.tb.Context(), l.bazarr, "", copyCode, append([]string{offsetSrt}, paths...)...); err != nil {
		l.tb.Fatal(err)
	}
	listed := func(ctx context.Context) error {
		subs, _, err := l.episodeSubtitles(ctx)
		if err != nil {
			return harness.NotYet(err)
		}
		for _, p := range paths {
			if !slices.ContainsFunc(subs, func(s subtitle) bool { return s.Path != nil && *s.Path == p }) {
				return harness.NotYet(errors.New(p + " is not listed yet"))
			}
		}
		return nil
	}
	if listed(l.tb.Context()) == nil {
		return
	}
	l.mustAPI(http.MethodPost, "/api/system/tasks", url.Values{"taskid": {"series_full_scan_subtitles"}}, http.StatusNoContent, nil)
	if err := harness.Poll(l.tb.Context(), syncWithin, healthEvery, listed); err != nil {
		l.tb.Fatalf("Bazarr never listed %v for the episode: %v", paths, err)
	}
}

// startSync copies offset.srt to path, beside the episode's video, has
// Bazarr index it, then asks Bazarr to sync it, as the UI's Sync does, to
// the episode's first audio track, a:0, with a largest offset of 10 s. An
// audio track is Bazarr's reference for an audio sync: a video reference
// would sync to the video's own embedded subtitles first. And Bazarr's default largest
// offset, 60 s, is longer than the fixture's 21.5 s, so ffsubsync's
// search wraps around it and lands 22 s off.
func startSync(l *library, path string) {
	l.tb.Helper()
	l.indexSubtitles([]string{path})
	l.mustAPI(http.MethodPatch, "/api/subtitles", syncForm(path), http.StatusNoContent, nil)
}

// syncForm is the subtitles API's form for startSync's sync of path.
func syncForm(path string) url.Values {
	return url.Values{
		"action": {"sync"}, "language": {"en"}, "path": {path}, "type": {"episode"},
		"id": {strconv.Itoa(episodeID)}, "reference": {"a:0"}, "max_offset_seconds": {"10"},
	}
}

// queueSyncsCode is Python that asks Bazarr's subtitles API on loopback,
// with "key", to sync a file once for each of "offsets", one request after
// another with "form" and that largest offset, as startSync does: the
// request comes as JSON on stdin, so the key is in no command line. The
// offsets differ so that the jobs stay distinct, whatever Bazarr's check
// for a job already queued compares. It exits 1 on any answer but 204.
const queueSyncsCode = `import json, sys, urllib.parse, urllib.request
req = json.load(sys.stdin)
for p in req["offsets"]:
    form = dict(req["form"], max_offset_seconds=[p])
    r = urllib.request.Request("http://127.0.0.1:8080/api/subtitles", method="PATCH",
        data=urllib.parse.urlencode(form, doseq=True).encode(),
        headers={"X-API-KEY": req["key"], "Content-Type": "application/x-www-form-urlencoded"})
    with urllib.request.urlopen(r, timeout=10) as resp:
        if resp.status != 204:
            sys.exit(f"syncing with {p}: {resp.status}")
`

// job is one of Bazarr's queued jobs, as its jobs API lists it.
type job struct {
	Name   string `json:"job_name"`
	Status string `json:"status"`
}

// jobs returns every job Bazarr lists.
func (l *library) jobs(ctx context.Context) ([]job, error) {
	status, body, err := l.api(ctx, http.MethodGet, "/api/system/jobs", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET /api/system/jobs: %d %s", status, harness.Clip(body))
	}
	var jobs struct {
		Data []job `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &jobs); err != nil {
		return nil, err
	}
	return jobs.Data, nil
}

// syncTakes bounds a sync of the fixture's 21.5 s.
const syncTakes = 2 * time.Minute

// waitSynced waits until the sync of path has completed.
func (l *library) waitSynced(path string) {
	l.tb.Helper()
	l.waitJob("the sync of "+path, func(name string) bool { return strings.HasSuffix(name, " "+path) })
}

// waitJob waits until the job Bazarr's jobs API lists whose name named
// matches has completed, as the UI's Jobs list shows it: Bazarr renames a
// job as it ends, so named can match its last name alone. A job that
// failed fails the test at once.
func (l *library) waitJob(what string, named func(string) bool) {
	l.tb.Helper()
	failed := ""
	err := harness.Poll(l.tb.Context(), syncTakes, healthEvery, func(ctx context.Context) error {
		jobs, err := l.jobs(ctx)
		if err != nil {
			return harness.NotYet(err)
		}
		i := slices.IndexFunc(jobs, func(j job) bool { return named(j.Name) })
		switch {
		case i < 0:
			return harness.NotYet(errors.New("no such job yet"))
		case jobs[i].Status == "failed":
			failed = jobs[i].Name
			return nil
		case jobs[i].Status != "completed":
			return harness.NotYet(fmt.Errorf("%s is %s", jobs[i].Name, jobs[i].Status))
		}
		return nil
	})
	switch {
	case err != nil:
		l.tb.Fatalf("%s never completed: %v", what, err)
	case failed != "":
		l.tb.Fatalf("%s failed: Bazarr's job %q", what, failed)
	}
}

// srtTimes is each cue's start and end in a SubRip file.
var srtTimes = regexp.MustCompile(`(\d+):(\d\d):(\d\d)[,.](\d{3}) --> (\d+):(\d\d):(\d\d)[,.](\d{3})`)

// cueTimes returns each cue's start and end, in seconds, in text.
func cueTimes(text string) [][2]float64 {
	all := srtTimes.FindAllStringSubmatch(text, -1)
	out := make([][2]float64, 0, len(all))
	for _, m := range all {
		var t [8]float64
		for i := range t {
			t[i], _ = strconv.ParseFloat(m[i+1], 64)
		}
		out = append(out, [2]float64{
			t[0]*3600 + t[1]*60 + t[2] + t[3]/1000,
			t[4]*3600 + t[5]*60 + t[6] + t[7]/1000,
		})
	}
	return out
}

// syncsWith starts a library with opts, syncs offset.srt to the episode's
// speech, and checks Bazarr's sync ends, completed, with every cue back
// within syncedWithin of where cues.tsv has it, and every cue's text
// kept. It returns the library, for what each VAD checks besides.
func syncsWith(t *testing.T, opts *libraryOptions) *library {
	t.Helper()
	e, image := underTest(t)
	tb := redacting(t)
	cues := readCues(tb)
	l := newLibrary(tb, e, image, opts)
	l.sync([]string{"de", "en", "fr"}, []string{"es"})
	startSync(l, syncedSrt)
	l.waitSynced(syncedSrt)
	text, err := inPython(tb.Context(), l.bazarr, "", readFileCode, syncedSrt)
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	got := cueTimes(text)
	harness.Equal(checks, "the synced subtitles keep every cue", len(cues), len(got))
	worst := 0.0
	for i := range min(len(cues), len(got)) {
		worst = max(worst, math.Abs(got[i][0]-cues[i].start), math.Abs(got[i][1]-cues[i].end))
	}
	checks.True(fmt.Sprintf("every cue is back within %.1f s of where it was, from %.1f s late", syncedWithin, shiftedBy),
		len(got) > 0 && worst <= syncedWithin, fmt.Sprintf("the furthest is %.3f s off", worst))
	harness.Equal(checks, "every cue's text is kept", strings.Join(cueTexts(cues, "en"), "\n"), strings.Join(subtitleTexts(text), "\n"))
	tb.Logf("the furthest cue is %.3f s from where it was", worst)
	return l
}

// childMaps returns what Bazarr's child has mapped, as /proc/<pid>/maps
// lists each file.
func (l *library) childMaps() []string {
	l.tb.Helper()
	pid, err := pidOf(l.tb.Context(), l.bazarr, childScript)
	if err != nil {
		l.tb.Fatal(err)
	}
	out, err := inPython(l.tb.Context(), l.bazarr, "", readFileCode, fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		l.tb.Fatal(err)
	}
	var files []string
	for _, line := range lines(out) {
		if f := strings.Fields(line); len(f) == 6 {
			files = append(files, f[5])
		}
	}
	return files
}

// loadedWebrtcvad reports whether Bazarr's child has webrtcvad's compiled
// module loaded.
func (l *library) loadedWebrtcvad() bool {
	l.tb.Helper()
	return slices.ContainsFunc(l.childMaps(), webrtcvadModule.MatchString)
}

// speechTotalCode is Python that runs ffsubsync, Bazarr's vendored one, on
// the episode's first audio track and offset.srt, as Bazarr's SubSyncer
// runs it but with the VAD sys.argv[1] names, and prints the total of
// speech its VAD found in the track, as ffsubsync logs it.
const speechTotalCode = `import io, logging, re, runpy, sys
runpy.run_path("/app/bazarr/app/libs.py")
from ffsubsync.ffsubsync import make_parser, run
log = io.StringIO()
logger = logging.getLogger("ffsubsync")
logger.addHandler(logging.StreamHandler(log))
logger.setLevel(logging.INFO)
run(make_parser().parse_args([sys.argv[2], "-i", sys.argv[3], "-o", "/tmp/speech-total.srt", "--ffmpegpath",
    "/usr/local/bin", "--vad", sys.argv[1], "--reference-stream", "a:0", "--max-offset-seconds", "10"]))
print(re.findall(r"total of speech segments: (\S+)", log.getvalue())[-1])
`

// speechTotal is the total of speech vad finds in the episode's audio,
// as ffsubsync logs it: webrtcvad and auditok each find their own.
func (l *library) speechTotal(vad string) string {
	l.tb.Helper()
	out, err := inPython(l.tb.Context(), l.bazarr, "", speechTotalCode, vad, episodeFile, offsetSrt)
	if err != nil {
		l.tb.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// loggedSpeechTotal is the total of speech ffsubsync logged, through
// Bazarr's log with debug on, in the sync syncsWith ran.
var loggedSpeechTotal = regexp.MustCompile(`total of speech segments: (\S+)`)

// syncedWithVAD checks that the sync syncsWith ran used vad, as
// Bazarr's SubSyncer gives ffsubsync: the total of speech ffsubsync
// logged in Bazarr's log is the one vad finds in the episode's audio,
// run directly, and not the one other finds.
func (l *library) syncedWithVAD(vad, other string) {
	l.tb.Helper()
	logs, err := l.bazarr.Logs(l.tb.Context())
	if err != nil {
		l.tb.Fatal(err)
	}
	m := loggedSpeechTotal.FindAllStringSubmatch(logs, -1)
	if len(m) == 0 {
		l.tb.Fatal("Bazarr's log holds no total of speech from ffsubsync")
	}
	logged, want, not := m[len(m)-1][1], l.speechTotal(vad), l.speechTotal(other)
	checks := harness.NewChecks(l.tb)
	checks.True(vad+" and "+other+" find different totals of speech in the episode's audio", want != not, want+" and "+not)
	harness.Equal(checks, "Bazarr's sync found the total of speech "+vad+" finds", want, logged)
}

// TestSubsyncWebrtcvad syncs offset.srt through the subtitles API (see
// syncsWith) with webrtcvad, the VAD Bazarr's SubSyncer picks when
// webrtcvad imports, as it does from the venv: every cue comes back
// within syncedWithin, the sync found the speech webrtcvad finds, and
// Bazarr's child has webrtcvad's compiled module loaded.
func TestSubsyncWebrtcvad(t *testing.T) {
	t.Parallel()
	l := syncsWith(t, &libraryOptions{})
	l.syncedWithVAD("webrtc", "auditok")
	harness.NewChecks(l.tb).True("Bazarr's child has webrtcvad's compiled module loaded", l.loadedWebrtcvad(), "")
}

// noWebrtcvad is a module named webrtcvad that fails to import, as
// webrtcvad does where it is not installed.
const noWebrtcvad = "raise ImportError('webrtcvad is not installed here: the acceptance suite hides it, so that Bazarr syncs with auditok')\n"

// TestSubsyncAuditok syncs offset.srt through the subtitles API (see
// syncsWith) with auditok, Bazarr's vendored, pure-Python VAD, which its
// SubSyncer picks when webrtcvad does not import: here a webrtcvad that
// raises ImportError, on Bazarr's PYTHONPATH, ahead of the venv's. Every
// cue comes back within syncedWithin, the sync found the speech auditok
// finds, which Bazarr's log, with debug on, carries from ffsubsync, and
// Bazarr's child never loaded webrtcvad's compiled module.
func TestSubsyncAuditok(t *testing.T) {
	t.Parallel()
	l := syncsWith(t, &libraryOptions{
		env:   map[string]string{"PYTHONPATH": configDir + "/no-webrtcvad"},
		files: map[string]string{"no-webrtcvad/webrtcvad.py": noWebrtcvad},
	})
	l.syncedWithVAD("auditok", "webrtc")
	harness.NewChecks(l.tb).True("Bazarr's child never loaded webrtcvad's compiled module", !l.loadedWebrtcvad(), "")
}

// syncsQueued is how many syncs TestStopDuringSync queues before each
// stop: each of the fixture's takes well under a second, and Bazarr's job
// queue starts a job every half second, so a stop comes while one runs and
// others wait.
const syncsQueued = 30

// stopsDuringSync is how many times TestStopDuringSync stops Bazarr while
// it syncs, and starts it again.
const stopsDuringSync = 30

// queueSyncs queues syncsQueued syncs at once, as a mass sync queues them,
// each of offset.srt, indexed by Bazarr, with a largest offset of its own,
// and waits until Bazarr's jobs API lists one of them running and more
// waiting. Bazarr runs one sync at a time. It returns how many it listed
// in each state.
func (l *library) queueSyncs() string {
	l.tb.Helper()
	l.indexSubtitles([]string{syncedSrt})
	offsets := make([]string, 0, syncsQueued)
	for i := range syncsQueued {
		offsets = append(offsets, fmt.Sprintf("10.%02d", i))
	}
	req, err := json.Marshal(map[string]any{"key": l.key, "offsets": offsets, "form": syncForm(syncedSrt)})
	if err != nil {
		l.tb.Fatal(err)
	}
	if _, err = inPython(l.tb.Context(), l.bazarr, string(req), queueSyncsCode); err != nil {
		l.tb.Fatal(err)
	}
	var seen string
	err = harness.Poll(l.tb.Context(), syncTakes, 50*time.Millisecond, func(ctx context.Context) error {
		jobs, jerr := l.jobs(ctx)
		if jerr != nil {
			return harness.NotYet(jerr)
		}
		count := map[string]int{}
		for _, j := range jobs {
			if strings.Contains(j.Name, syncedSrt) {
				count[j.Status]++
			}
		}
		seen = fmt.Sprint(count)
		if count["running"] == 0 || count["pending"] == 0 {
			return harness.NotYet(errors.New("syncs " + seen))
		}
		return nil
	})
	if err != nil {
		l.tb.Fatalf("Bazarr never listed a sync running with more waiting, the last time %s: %v", seen, err)
	}
	return seen
}

// TestStopDuringSync stops Bazarr as a user does, with <engine> stop,
// while it syncs, stopsDuringSync times over, on one /config: each time
// syncsQueued syncs are queued (see queueSyncs), and the stop comes once
// one runs and more wait. Each time PID 1 exits 0 within
// supervise.StopBound, Bazarr's database is closed cleanly, its
// write-ahead log gone or empty, and the next start is healthy. Before
// build/patches/stop-jobs.patch, Bazarr closed its database under the
// running sync, and its child could crash in SQLite: the container exited
// 150, with the log left behind.
func TestStopDuringSync(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	l := newLibrary(tb, e, image, &libraryOptions{})
	l.sync([]string{"de", "en", "fr"}, []string{"es"})
	checks := harness.NewChecks(tb)
	var slowest time.Duration
	for i := 1; i <= stopsDuringSync; i++ {
		seen := l.queueSyncs()
		took, code := stop(tb, e, l.bazarr)
		slowest = max(slowest, took)
		tb.Logf("stop %d came while Bazarr's syncs were %s", i, seen)
		harness.Equal(checks, fmt.Sprintf("stop %d: the container exits 0", i), 0, code)
		checks.True(fmt.Sprintf("stop %d: PID 1 exits within %s of the stop", i, supervise.StopBound), took < supervise.StopBound, took.String())
		wal := walLeft(tb, e, image, l.config)
		checks.True(fmt.Sprintf("stop %d: Bazarr's write-ahead log is gone or empty", i), wal == "absent" || wal == "0", wal+" bytes")
		if tb.Failed() {
			return
		}
		startAgain(tb, e, l.bazarr)
		if err := waitHealthy(tb.Context(), l.bazarr); err != nil {
			tb.Fatalf("the start after stop %d: Bazarr never became healthy: %v", i, err)
		}
	}
	tb.Logf("%s, %d stops during syncs: the slowest took %s to PID 1's exit", e.Name(), stopsDuringSync, slowest)
}
