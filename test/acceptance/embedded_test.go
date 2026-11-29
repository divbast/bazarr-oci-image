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
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// mediaInfoLib is the library knowit loads MediaInfo through, by ctypes,
// before it would run the mediainfo program.
const mediaInfoLib = "/usr/local/mediainfo/lib/libmediainfo.so.0"

// analysisCode is Python that prints, as JSON, what Bazarr recorded of
// its last analysis of the episode's and the movie's files, as
// utilities/video_analyzer.py pickles it into each row's ffprobe_cache:
// for each parser, ffprobe and mediainfo, the language and format knowit
// gave each subtitle track, or null where that parser has no record. It
// runs Bazarr's own app/libs.py first, so the pickle's classes import as
// Bazarr's do, and reads the database read-only.
const analysisCode = `import json, pickle, runpy, sqlite3
runpy.run_path("/app/bazarr/app/libs.py")
db = sqlite3.connect("file:/config/db/bazarr.db?mode=ro", uri=True)
out = {}
for name, table, key in (("episode", "table_episodes", "sonarrEpisodeId"), ("movie", "table_movies", "radarrId")):
    row = db.execute(f"SELECT ffprobe_cache FROM {table} WHERE {key} = 1").fetchone()
    data = pickle.loads(row[0]) if row and row[0] else {}
    out[name] = {}
    for parser in ("ffprobe", "mediainfo"):
        found = data.get(parser) or {}
        out[name][parser] = [[str(s.get("language")), str(s.get("format"))] for s in found.get("subtitle", [])] if found else None
print(json.dumps(out))
`

// analysis is what analysisCode prints: per file, per parser, each
// subtitle track's language and format.
type analysis map[string]map[string]*[][2]string

// analysed returns what Bazarr recorded of its last analysis of the two
// files.
func (l *library) analysed(ctx context.Context) (analysis, error) {
	out, err := inPython(ctx, l.bazarr, "", analysisCode)
	if err != nil {
		return nil, err
	}
	var a analysis
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		return nil, fmt.Errorf("reading Bazarr's analysis: %w: %s", err, harness.Clip(out))
	}
	return a, nil
}

// tracks is a's tracks of file by parser, as "language format" each, and
// "none" when that parser has no record.
func (a analysis) tracks(file, parser string) string {
	t := a[file][parser]
	if t == nil {
		return "none"
	}
	s := make([]string, 0, len(*t))
	for _, tr := range *t {
		s = append(s, tr[0]+" "+tr[1])
	}
	return strings.Join(s, ", ")
}

// rescan has Bazarr index both files again, as each series' and movie's
// "Scan disk" in the UI does, and waits until its analysis holds parser's
// record of both files.
func (l *library) rescan(parser string) analysis {
	l.tb.Helper()
	l.mustAPI(http.MethodPatch, "/api/series", url.Values{"seriesid": {strconv.Itoa(seriesID)}, "action": {"scan-disk"}}, http.StatusNoContent, nil)
	l.mustAPI(http.MethodPatch, "/api/movies", url.Values{"radarrid": {strconv.Itoa(movieID)}, "action": {"scan-disk"}}, http.StatusNoContent, nil)
	var a analysis
	err := harness.Poll(l.tb.Context(), syncWithin, healthEvery, func(ctx context.Context) error {
		var err error
		if a, err = l.analysed(ctx); err != nil {
			return harness.NotYet(err)
		}
		if a["episode"][parser] == nil || a["movie"][parser] == nil {
			return harness.NotYet(errors.New("no " + parser + " record of both files yet"))
		}
		return nil
	})
	if err != nil {
		l.tb.Fatalf("Bazarr never analysed both files with %s: %v", parser, err)
	}
	return a
}

// mapsCode is Python that prints whether the process sys.argv[1] has the
// file sys.argv[2] mapped, as /proc/<pid>/maps lists it.
const mapsCode = `import sys
print(any(line.rstrip().endswith(" " + sys.argv[2]) for line in open(f"/proc/{sys.argv[1]}/maps")))
`

// mapped reports whether Bazarr's child, which analyses the files, has
// path loaded.
func (l *library) mapped(path string) bool {
	l.tb.Helper()
	pid, err := pidOf(l.tb.Context(), l.bazarr, childScript)
	if err != nil {
		l.tb.Fatal(err)
	}
	out, err := inPython(l.tb.Context(), l.bazarr, "", mapsCode, strconv.Itoa(pid), path)
	if err != nil {
		l.tb.Fatal(err)
	}
	return strings.TrimSpace(out) == "True"
}

// embeddedParser starts a library, sets Bazarr's embedded subtitles
// parser to parser through the settings API, as Settings > Subtitles
// saves it, has Bazarr index both files again, and checks it lists the
// fixture's four embedded languages, English, French and German in the
// episode's MKV and Spanish in the movie's MP4, and that its analysis of
// the two holds parser's record alone, with each track's language and
// format. It returns the library, for what each parser checks besides.
func embeddedParser(t *testing.T, parser string) *library {
	t.Helper()
	e, image := underTest(t)
	tb := redacting(t)
	l := newLibrary(tb, e, image, &libraryOptions{})
	l.sync([]string{"de", "en", "fr"}, []string{"es"})
	l.settings(url.Values{"settings-general-embedded_subtitles_parser": {parser}})
	a := l.rescan(parser)
	checks := harness.NewChecks(tb)
	l.waitTracks("the episode", l.episodeSubtitles, []string{"de", "en", "fr"})
	l.waitTracks("the movie", l.movieSubtitles, []string{"es"})
	other := map[string]string{"ffprobe": "mediainfo", "mediainfo": "ffprobe"}[parser]
	for file, want := range map[string]string{
		"episode": wantTracks[parser]["episode"],
		"movie":   wantTracks[parser]["movie"],
	} {
		harness.Equal(checks, "Bazarr's "+parser+" analysis of the "+file+" lists each subtitle track's language and format", want, a.tracks(file, parser))
		harness.Equal(checks, "Bazarr's analysis of the "+file+" holds no "+other+" record", "none", a.tracks(file, other))
	}
	return l
}

// wantTracks is what each parser gives the fixture's subtitle tracks, as
// knowit 0.5.11 names their languages and formats. It names no format for
// WebVTT, from either parser, so Bazarr records none: TestExtractEmbedded
// proves that track is WebVTT.
var wantTracks = map[string]map[string]string{
	"ffprobe":   {"episode": "en ASS, fr SubRip, de None", "movie": "es MOV Text"},
	"mediainfo": {"episode": "en ASS, fr SubRip, de None", "movie": "es TX3G"},
}

// TestEmbeddedFfprobe sets Bazarr's embedded subtitles parser to ffprobe,
// through the settings API, and checks Bazarr lists the fixture's four
// embedded subtitle languages, and its ffprobe analysis their codecs (see
// embeddedParser).
func TestEmbeddedFfprobe(t *testing.T) {
	t.Parallel()
	embeddedParser(t, "ffprobe")
}

// TestEmbeddedMediainfo sets Bazarr's embedded subtitles parser to
// mediainfo, through the settings API, and checks Bazarr lists the
// fixture's four embedded subtitle languages, and its mediainfo analysis
// their codecs (see embeddedParser); and that knowit read them through
// MediaInfo's library, not the mediainfo program: Bazarr's child has
// libmediainfo.so.0 mapped. knowit's MediaInfo provider tries the library
// first, through ctypes, and takes the program only when the library
// does not load, which then leaves nothing of it mapped. knowit logs its
// choice at debug level alone, which Bazarr's log does not carry.
func TestEmbeddedMediainfo(t *testing.T) {
	t.Parallel()
	l := embeddedParser(t, "mediainfo")
	harness.NewChecks(l.tb).True("Bazarr's child has "+mediaInfoLib+" loaded", l.mapped(mediaInfoLib), "")
}

// cuesFile is what the fixtures' subtitles are made from: per cue, its
// start and end in seconds, then its text in each of cueLanguages.
const cuesFile = "../fixtures/src/cues.tsv"

// cueLanguages are cuesFile's text columns, by their ISO 639-1 codes.
var cueLanguages = []string{"en", "fr", "de", "es"}

// cue is one line of cuesFile.
type cue struct {
	start, end float64
	text       map[string]string
}

// readCues returns cuesFile's cues.
func readCues(tb testing.TB) []cue {
	tb.Helper()
	data, err := os.ReadFile(cuesFile)
	if err != nil {
		tb.Fatal(err)
	}
	rows := lines(string(data))
	cues := make([]cue, 0, len(rows))
	for _, line := range rows {
		f := strings.Split(line, "\t")
		if len(f) != 2+len(cueLanguages) {
			tb.Fatalf("%s: %q has %d fields, want %d", cuesFile, line, len(f), 2+len(cueLanguages))
		}
		c := cue{text: map[string]string{}}
		var serr, eerr error
		c.start, serr = strconv.ParseFloat(f[0], 64)
		c.end, eerr = strconv.ParseFloat(f[1], 64)
		if serr != nil || eerr != nil {
			tb.Fatalf("%s: %q: %v %v", cuesFile, line, serr, eerr)
		}
		for i, lang := range cueLanguages {
			c.text[lang] = f[2+i]
		}
		cues = append(cues, c)
	}
	return cues
}

// cueTexts is each cue's text in lang.
func cueTexts(cues []cue, lang string) []string {
	out := make([]string, 0, len(cues))
	for _, c := range cues {
		out = append(out, c.text[lang])
	}
	return out
}

// assTags are an ASS line's override blocks, such as {\i1}.
var assTags = regexp.MustCompile(`\{[^}]*\}`)

// subtitleTexts returns the text of each cue in a subtitle file, as
// SubRip, WebVTT or ASS writes it: for SubRip and WebVTT the lines after
// each timing line, for ASS each Dialogue line's text, its override tags
// left out, each joined by a space.
func subtitleTexts(text string) []string {
	var out []string
	if strings.Contains(text, "[Events]") {
		for l := range strings.SplitSeq(text, "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), "Dialogue:"); ok {
				f := strings.SplitN(rest, ",", 10)
				if len(f) == 10 {
					out = append(out, strings.ReplaceAll(assTags.ReplaceAllString(f[9], ""), `\N`, " "))
				}
			}
		}
		return out
	}
	var cur []string
	in := false
	for l := range strings.SplitSeq(strings.ReplaceAll(text, "\r", ""), "\n") {
		switch {
		case strings.Contains(l, "-->"):
			in, cur = true, make([]string, 0, 1)
		case in && strings.TrimSpace(l) == "":
			out, in = append(out, strings.Join(cur, " ")), false
		case in:
			cur = append(cur, l)
		}
	}
	if in {
		out = append(out, strings.Join(cur, " "))
	}
	return out
}

// readDone returns what the file at path holds, read once the job Bazarr
// wrote it in, whose last name is job, has completed. Bazarr's ffmpeg
// creates a subtitle file at its final path and writes it a few
// milliseconds later, so a read the moment the file exists can find it
// empty.
func (l *library) readDone(job, path string) string {
	l.tb.Helper()
	l.waitJob("Bazarr's job "+job, func(name string) bool { return name == job })
	text, err := inPython(l.tb.Context(), l.bazarr, "", readFileCode, path)
	if err != nil {
		l.tb.Fatalf("Bazarr's job %q completed, but %s cannot be read: %v", job, path, err)
	}
	return text
}

// beside is the path of the subtitles Bazarr writes beside the episode's
// file, in lang, with ext.
func beside(lang, ext string) string {
	return showDir + "/S01E01 – Pilot." + lang + "." + ext
}

// spanishProfile is a languages profile of Spanish alone, as the UI's
// Languages settings save one.
const spanishProfile = `[{"profileId": 1, "name": "Spanish", "cutoff": null, "items": [{"id": 1, "language": "es", "audio_exclude": "False", "audio_only_include": "False", "hi": "False", "forced": "False"}], "mustContain": [], "mustNotContain": [], "originalFormat": 0, "tag": null}]`

// TestExtractEmbedded extracts each of the episode's embedded text
// tracks through the subtitles API's extract action, as the UI's
// Extract does, and checks Bazarr writes each beside the video, in its
// own format, with every cue's text as cues.tsv has it, each read once
// Bazarr's job that wrote it has completed (see readDone): English ASS as
// S01E01 – Pilot.en.ass, French SubRip as .fr.srt and German WebVTT as
// .de.vtt. Bazarr 1.6.2's extraction copies a track and takes ass, subrip
// and webvtt alone (subtitles/embedded.py), so the movie's Spanish
// mov_text track comes out the way Bazarr takes that one, through its
// embedded subtitles provider, which converts it to SubRip: a manual
// search for the movie, under a Spanish profile, and a download of what
// the provider found, written as S01E01 – Pilot.es.srt.
func TestExtractEmbedded(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	cues := readCues(tb)
	l := newLibrary(tb, e, image, &libraryOptions{})
	l.sync([]string{"de", "en", "fr"}, []string{"es"})
	subs, _, err := l.episodeSubtitles(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	ext := map[string]string{"en": "ass", "fr": "srt", "de": "vtt"}
	var extracted []string
	for _, s := range subs {
		if s.Path != nil || s.TrackID == nil {
			continue
		}
		l.mustAPI(http.MethodPatch, "/api/subtitles", url.Values{
			"action": {"extract"}, "language": {s.Code2}, "type": {"episode"},
			"id": {strconv.Itoa(episodeID)}, "subtitles_id": {strconv.Itoa(s.ID)},
		}, http.StatusNoContent, nil)
		path := beside(s.Code2, ext[s.Code2])
		extracted = append(extracted, s.Code2)
		got := subtitleTexts(l.readDone("Extracted "+path, path))
		harness.Equal(checks, "Bazarr writes the "+s.Code2+" track to "+path+", every cue as it was", strings.Join(cueTexts(cues, s.Code2), "\n"), strings.Join(got, "\n"))
	}
	slices.Sort(extracted)
	harness.Equal(checks, "each of the episode's three embedded tracks was extracted", "de en fr", strings.Join(extracted, " "))

	l.settings(url.Values{
		"languages-enabled": {"es"}, "languages-profiles": {spanishProfile},
		"settings-general-enabled_providers": {"embeddedsubtitles"},
	})
	l.mustAPI(http.MethodPost, "/api/movies", url.Values{"radarrid": {strconv.Itoa(movieID)}, "profileid": {"1"}}, http.StatusNoContent, nil)
	var found struct {
		Data []struct {
			Provider string `json:"provider"`
			Language string `json:"language"`
			Subtitle string `json:"subtitle"`
		} `json:"data"`
	}
	l.mustAPI(http.MethodGet, fmt.Sprintf("/api/providers/movies?radarrid=%d", movieID), nil, http.StatusOK, &found)
	if len(found.Data) != 1 || found.Data[0].Provider != "embeddedsubtitles" || found.Data[0].Language != "es" {
		tb.Fatalf("the embedded subtitles provider found %+v, want the one Spanish track", found.Data)
	}
	l.mustAPI(http.MethodPost, "/api/providers/movies", url.Values{
		"radarrid": {strconv.Itoa(movieID)}, "hi": {"False"}, "forced": {"False"}, "original_format": {"False"},
		"provider": {"embeddedsubtitles"}, "subtitle": {found.Data[0].Subtitle},
	}, http.StatusNoContent, nil)
	path := beside("es", "srt")
	got := subtitleTexts(l.readDone("Manually downloaded Subtitles for Ünïcode Movie (2026)", path))
	harness.Equal(checks, "Bazarr writes the movie's mov_text track to "+path+", every cue as it was", strings.Join(cueTexts(cues, "es"), "\n"), strings.Join(got, "\n"))
}

// firstAnalysesCode is Python that sets up a fresh process as Bazarr's
// child is when Sonarr's and Radarr's syncs start together: Bazarr's own
// app/libs.py first, so knowit is Bazarr's bundled copy, then two threads
// that start at once and each run the process's first knowit analysis,
// with the ffprobe provider, as Bazarr's video_analyzer does, one on the
// episode's MKV and one on the movie's MP4. It prints "ok", or the last
// error line of what failed, for each, on one line.
const firstAnalysesCode = `import runpy, sys, threading
runpy.run_path("/app/bazarr/app/libs.py")
from knowit.api import know
barrier = threading.Barrier(2)
got = {}
def analyse(path):
    barrier.wait()
    try:
        know(video_path=path, context={"provider": "ffmpeg", "ffmpeg": "/usr/local/bin/ffprobe"})
        got[path] = "ok"
    except Exception as e:
        errors = [l.strip() for l in str(e).splitlines() if "Error" in l]
        got[path] = errors[-1][:200] if errors else type(e).__name__
threads = [threading.Thread(target=analyse, args=(p,)) for p in sys.argv[1:]]
for t in threads:
    t.start()
for t in threads:
    t.join()
print(" | ".join(got[p] for p in sys.argv[1:]))
`

// manyStartsCode is Python that runs firstAnalysesCode in sys.argv[1]
// fresh processes, sys.argv[2] at a time, on the files after them, and
// prints, as JSON, how many came back with both analyses "ok", and each
// other answer with how often it came.
const manyStartsCode = `import collections, concurrent.futures, json, subprocess, sys
runs, parallel, code, files = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3], sys.argv[4:]
def one(_):
    r = subprocess.run([sys.executable, "-I", "-c", code] + files, capture_output=True, text=True, timeout=120)
    return r.stdout.strip() or "exit %d: %s" % (r.returncode, (r.stderr.strip().splitlines() or [""])[-1][:200])
with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
    answers = collections.Counter(pool.map(one, range(runs)))
ok = answers.pop(" | ".join(["ok"] * len(files)), 0)
print(json.dumps({"ok": ok, "failed": dict(answers)}))
`

// concurrentStarts is how many fresh processes TestConcurrentFirstAnalyses
// starts, and startsAtOnce how many of them run at a time.
const (
	concurrentStarts = 100
	startsAtOnce     = 4
)

// TestConcurrentFirstAnalyses runs, in the image's Python under the
// contract, concurrentStarts fresh processes that each start two first
// knowit analyses at once (see firstAnalysesCode), as Bazarr's child does
// when its Sonarr and Radarr syncs start together, and requires every
// analysis to succeed. knowit's MediaInfo provider reads the library's
// version when it is set up, and MediaInfoLib answers a query with no
// handle in one buffer it shares, outside its lock: two threads asking at
// once could read each other's half-written answer, and one analysis
// failed, with ctypes' ValueError, in about one start in twenty, leaving
// that file with no embedded subtitles in Bazarr.
// build/patches/knowit-version.patch asks through a handle of the
// caller's own.
func TestConcurrentFirstAnalyses(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	abs, err := filepath.Abs(fixturesDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Mounts:     []harness.Mount{{Source: abs, Target: mediaDir, ReadOnly: true}},
		Entrypoint: []string{venvPython},
		Args: []string{
			"-I", "-c", manyStartsCode, strconv.Itoa(concurrentStarts), strconv.Itoa(startsAtOnce),
			firstAnalysesCode, episodeFile, movieFile,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != 0 {
		t.Fatalf("the venv's Python exits %d: %s", res.Code, harness.Clip(string(res.Stderr)))
	}
	var got struct {
		OK     int            `json:"ok"`
		Failed map[string]int `json:"failed"`
	}
	if err = json.Unmarshal(res.Stdout, &got); err != nil {
		t.Fatalf("the output is no JSON: %v: %s", err, res.Stdout)
	}
	harness.Equal(harness.NewChecks(t), fmt.Sprintf("all %d starts analyse both files", concurrentStarts),
		fmt.Sprintf("%d ok, failed: map[]", concurrentStarts), fmt.Sprintf("%d ok, failed: %v", got.OK, got.Failed))
}
