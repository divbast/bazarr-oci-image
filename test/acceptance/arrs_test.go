// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// Where the media fixtures are, and where every container here sees them.
const (
	// mediaDir is where the media volume is mounted, in Bazarr's
	// container and the fake Sonarr and Radarr's alike, so the paths they
	// report are Bazarr's own, with no path mapping.
	mediaDir = "/media"
	// showDir is the series' folder, and the movie's: every fixture sits
	// in it, under a name that is not ASCII.
	showDir = mediaDir + "/Ünïcode Show"
	// episodeFile is the Sonarr episode's file, and movieFile the Radarr
	// movie's, its MP4 twin.
	episodeFile = showDir + "/S01E01 – Pilot.mkv"
	movieFile   = showDir + "/S01E01 – Pilot.mp4"
)

// The fake Sonarr and Radarr's ports, and the IDs they give the one series,
// episode and movie they hold.
const (
	sonarrPort = 8989
	radarrPort = 7878
	seriesID   = 1
	episodeID  = 1
	movieID    = 1
	httpsPort  = 8443
)

// fakeArrCode is Python that answers, as Sonarr 4 and Radarr 5 answer
// them, the calls Bazarr makes of each at a sync (bazarr/sonarr and
// bazarr/radarr), and those alone (see arrCalls): the version, the root
// folders, the tags, the series and its episodes with their files, the
// quality profiles and the movies. Sonarr holds one series,
// Ünïcode Show, with S01E01 – Pilot.mkv as its first episode's file, and
// Radarr one movie, whose file is S01E01 – Pilot.mp4 beside it; each
// file's size is the size it has in /media. EPISODE_FILE, when set, names
// the episode's file in the series' folder instead. It listens on sonarrPort and
// radarrPort, refuses a call without the API key ARR_KEY names, answers 404 to
// any other path, and prints a line for each call, "<app> <method> <path>",
// the query left out, as it answers it, or "<app> <method> unanswered
// <path>". With
// TLS_CERT and TLS_KEY set, it also serves /media over HTTPS on httpsPort,
// with that certificate, printing a line for each request.
const fakeArrCode = `import http.server, json, os, sys, threading, urllib.parse
key = os.environ["ARR_KEY"]
show = "/media/Ünïcode Show"
episode_path = show + "/" + os.environ.get("EPISODE_FILE", "S01E01 – Pilot.mkv")
movie_path = show + "/S01E01 – Pilot.mp4"
quality = {"quality": {"id": 3, "name": "WEBDL-1080p", "source": "web", "resolution": 1080}}
english = {"id": 1, "name": "English"}
media_info = {"audioCodec": "Opus", "audioChannels": 1, "audioLanguages": "eng", "videoCodec": "MPEG4"}
def episode_file():
    return {"id": 1, "seriesId": 1, "seasonNumber": 1, "relativePath": os.path.basename(episode_path), "path": episode_path,
            "size": os.path.getsize(episode_path), "sceneName": "", "quality": quality, "languages": [english],
            "mediaInfo": media_info}
def series():
    return {"id": 1, "title": "Ünïcode Show", "sortTitle": "unicode show", "path": show, "tvdbId": 100001,
            "imdbId": "tt0100001", "year": 2026, "seriesType": "standard", "monitored": True, "ended": False,
            "tags": [], "images": [], "alternateTitles": [], "overview": "", "qualityProfileId": 1,
            "originalLanguage": english, "seasons": [{"seasonNumber": 1, "monitored": True}]}
def episode():
    return {"id": 1, "seriesId": 1, "tvdbId": 200001, "episodeFileId": 1, "seasonNumber": 1, "episodeNumber": 1,
            "absoluteEpisodeNumber": 1, "title": "Pilot", "hasFile": True, "monitored": True,
            "episodeFile": episode_file()}
def movie():
    return {"id": 1, "title": "Ünïcode Movie", "sortTitle": "unicode movie", "year": 2026, "tmdbId": 300001,
            "imdbId": "tt0300001", "path": show, "hasFile": True, "monitored": True, "tags": [], "images": [],
            "alternateTitles": [], "overview": "", "qualityProfileId": 1, "originalLanguage": english,
            "movieFile": {"id": 1, "movieId": 1, "relativePath": "S01E01 – Pilot.mp4", "path": movie_path,
                          "size": os.path.getsize(movie_path), "sceneName": "", "quality": quality,
                          "languages": [english], "mediaInfo": media_info}}
root = [{"id": 1, "path": "/media", "accessible": True, "freeSpace": 1 << 30, "unmappedFolders": []}]
answers = {
    "sonarr": {
        "/api/v3/system/status": lambda: {"appName": "Sonarr", "version": "4.0.17.2952"},
        "/api/v3/rootfolder": lambda: root,
        "/api/v3/tag": lambda: [],
        "/api/v3/series": lambda: [series()],
        "/api/v3/episode": lambda: [episode()],
    },
    "radarr": {
        "/api/v3/system/status": lambda: {"appName": "Radarr", "version": "5.28.0.10274"},
        "/api/v3/rootfolder": lambda: root,
        "/api/v3/tag": lambda: [],
        "/api/v3/movie": lambda: [movie()],
        "/api/v3/qualityprofile": lambda: [{"id": 1, "name": "Any", "language": english}],
    },
}
def handler(app):
    class Answer(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            u = urllib.parse.urlsplit(self.path)
            q = urllib.parse.parse_qs(u.query)
            given = q.get("apikey", [self.headers.get("X-Api-Key", "")])[0]
            path = u.path.rstrip("/")
            answer = answers[app].get(path)
            if given != key:
                status, body = 401, b"Unauthorized"
            elif answer is None:
                status, body = 404, b"Not Found"
            else:
                status, body = 200, json.dumps(answer()).encode()
            print(app, self.command, path if answer else "unanswered " + path, flush=True)
            self.send_response(status)
            self.send_header("Content-Type", "application/json" if status == 200 else "text/plain")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        do_POST = do_PUT = do_GET
        def log_message(self, *args):
            pass
    return Answer
for app, port in (("sonarr", 8989), ("radarr", 7878)):
    srv = http.server.ThreadingHTTPServer(("0.0.0.0", port), handler(app))
    threading.Thread(target=srv.serve_forever, daemon=True).start()
if os.environ.get("TLS_CERT"):
    import functools, ssl
    for name in ("cert", "key"):
        with open(f"/tmp/{name}.pem", "w") as f:
            f.write(os.environ["TLS_" + name.upper()])
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain("/tmp/cert.pem", "/tmp/key.pem")
    class Files(http.server.SimpleHTTPRequestHandler):
        def log_message(self, fmt, *args):
            print("https", fmt % args, flush=True)
    srv = http.server.ThreadingHTTPServer(("0.0.0.0", 8443), functools.partial(Files, directory="/media"))
    srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
print("listening", flush=True)
threading.Event().wait()
`

// copyMediaCode is Python, run as root, that copies the fixtures, bind
// mounted read-only at /fixtures, into the media volume at /media, and
// writes there the files the JSON object in sys.argv[1] maps from their
// paths in /media, all owned by uid 65532, so Bazarr can write the
// subtitles it makes beside them.
const copyMediaCode = `import json, os, shutil, sys
shutil.copytree("/fixtures", "/media", dirs_exist_ok=True, ignore=shutil.ignore_patterns("*.license"))
for rel, text in json.loads(sys.argv[1]).items():
    open(os.path.join("/media", rel), "w").write(text)
for d, ds, fs in os.walk("/media"):
    for p in [d] + [os.path.join(d, f) for f in fs]:
        os.chown(p, 65532, 65532)
`

// mediaVolume is a new volume holding the fixtures, and extra, as
// copyMediaCode writes them.
func mediaVolume(tb testing.TB, e harness.Engine, image string, extra map[string]string) harness.Mount {
	tb.Helper()
	abs, err := filepath.Abs(fixturesDir)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(abs, "Ünïcode Show", "S01E01 – Pilot.mkv")); err != nil {
		tb.Fatalf("the media fixtures are missing: run just fixtures: %v", err)
	}
	name, err := e.Volume(tb.Context(), tb, "")
	if err != nil {
		tb.Fatal(err)
	}
	vol := harness.Mount{Source: name, Target: mediaDir, Volume: true}
	files, err := json.Marshal(cmpOr(extra))
	if err != nil {
		tb.Fatal(err)
	}
	res, err := e.Run(tb.Context(), tb, &harness.RunSpec{
		Image: image, Network: "none", Confine: asRoot,
		Mounts:     []harness.Mount{{Source: abs, Target: "/fixtures", ReadOnly: true}, vol},
		Entrypoint: []string{venvPython}, Args: []string{"-I", "-c", copyMediaCode, string(files)},
	})
	if err != nil || res.Code != 0 {
		tb.Fatalf("copying the fixtures into %s: %v, exit %d: %s", name, err, res.Code, res.Stderr)
	}
	return vol
}

// library is a Bazarr connected to a fake Sonarr and Radarr, on a network
// of their own with no route out, all three seeing the media volume at
// /media.
type library struct {
	tb      *redactor
	e       harness.Engine
	image   string
	bazarr  *harness.Container
	arrs    *harness.Container
	key     string
	media   harness.Mount
	config  harness.Mount
	network string
}

// libraryOptions changes how newLibrary starts Bazarr.
type libraryOptions struct {
	// settings are lines added to config.yaml's general section.
	settings []string
	// env is added to Bazarr's environment.
	env map[string]string
	// files are written to /config before Bazarr starts, by their paths
	// there, owned by uid 65532.
	files map[string]string
	// media are written to /media in the same way.
	media map[string]string
	// arrEnv is added to the fake Sonarr and Radarr's environment.
	arrEnv map[string]string
	// hosts are added to Bazarr's /etc/hosts, each name at the fake
	// Sonarr and Radarr's address.
	hosts []string
}

// cmpOr is m, or an empty map for none, which JSON writes as {}.
func cmpOr(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// writeFilesCode is Python, run as root, that writes the files the JSON
// object in sys.argv[1] maps from their paths in /config, owned by uid
// 65532 with the directories it makes.
const writeFilesCode = `import json, os, sys
for rel, text in json.loads(sys.argv[1]).items():
    path = os.path.join("/config", rel)
    d = os.path.dirname(path)
    os.makedirs(d, exist_ok=True)
    while d != "/config":
        os.chown(d, 65532, 65532)
        d = os.path.dirname(d)
    open(path, "w").write(text)
    os.chown(path, 65532, 65532)
`

// newLibrary starts a fake Sonarr and Radarr, then Bazarr, with a
// config.yaml that connects it to both, and returns them once Bazarr is
// healthy. Nothing is synced yet: sync does that.
func newLibrary(tb *redactor, e harness.Engine, image string, opts *libraryOptions) *library {
	tb.Helper()
	ctx := tb.Context()
	l := &library{tb: tb, e: e, image: image}
	var err error
	if l.network, err = e.Network(ctx, tb, "", "", true); err != nil {
		tb.Fatal(err)
	}
	l.media = mediaVolume(tb, e, image, opts.media)
	arrKey := randomHex(tb, 16)
	hideKey(tb, arrKey)
	l.arrs = startArrs(tb, e, image, l.network, l.media, arrKey, opts.arrEnv)
	in, err := l.arrs.Inspect(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	if in.IP == "" {
		tb.Fatalf("%s reports no address for %s on %s", e.Name(), l.arrs, l.network)
	}
	general := slices.Concat([]string{"  ip: '*'", "  use_sonarr: true", "  use_radarr: true", "  debug: true", "  embedded_subs_show_desired: false"}, opts.settings)
	yaml := "general:\n" + strings.Join(general, "\n") + "\n" +
		fmt.Sprintf("sonarr:\n  ip: %s\n  port: %d\n  apikey: %s\n  base_url: /\n  ssl: false\n", in.IP, sonarrPort, arrKey) +
		fmt.Sprintf("radarr:\n  ip: %s\n  port: %d\n  apikey: %s\n  base_url: /\n  ssl: false\n", in.IP, radarrPort, arrKey)
	l.config = carryOver(tb, e, image, yaml)
	if len(opts.files) > 0 {
		files, jerr := json.Marshal(opts.files)
		if jerr != nil {
			tb.Fatal(jerr)
		}
		res, rerr := e.Run(ctx, tb, &harness.RunSpec{
			Image: image, Network: "none", Confine: asRoot, Mounts: []harness.Mount{l.config},
			Entrypoint: []string{venvPython}, Args: []string{"-I", "-c", writeFilesCode, string(files)},
		})
		if rerr != nil || res.Code != 0 {
			tb.Fatalf("writing files to /config: %v, exit %d: %s", rerr, res.Code, res.Stderr)
		}
	}
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), l.config, l.media)
	spec.Network, spec.Env = l.network, opts.env
	for _, h := range opts.hosts {
		spec.Extra = append(spec.Extra, "--add-host", h+":"+in.IP)
	}
	if l.bazarr, err = e.Start(ctx, tb, &spec); err != nil {
		tb.Fatal(err)
	}
	if err = waitHealthy(ctx, l.bazarr); err != nil {
		tb.Fatalf("Bazarr never became healthy: %v", err)
	}
	if l.key, err = apiKey(ctx, l.bazarr); err != nil {
		tb.Fatal(err)
	}
	hideKey(tb, l.key)
	return l
}

// keyMask is how much of an API key's tail Bazarr's log writes as x.
const keyMask = 8

// hideKey has tb hide key, and what Bazarr's log leaves of it: it writes
// every apikey= with its last keyMask characters masked, and the rest as
// it is.
func hideKey(tb *redactor, key string) {
	tb.hide(key, key[:len(key)-keyMask])
}

// startArrs starts the fake Sonarr and Radarr, fakeArrCode, in a
// container of the image on network, with media read-only, and returns
// it once it listens.
func startArrs(tb *redactor, e harness.Engine, image, network string, media harness.Mount, key string, env map[string]string) *harness.Container {
	tb.Helper()
	ro := media
	ro.ReadOnly = true
	arrEnv := maps.Clone(env)
	if arrEnv == nil {
		arrEnv = map[string]string{}
	}
	arrEnv["ARR_KEY"] = key
	c, err := e.Start(tb.Context(), tb, &harness.RunSpec{
		Image: image, Network: network, Confine: harness.Contract(tmpfsSize), Mounts: []harness.Mount{ro},
		Env:        arrEnv,
		Entrypoint: []string{venvPython}, Args: []string{"-I", "-c", fakeArrCode},
		Extra: engineLogs(e),
	})
	if err != nil {
		tb.Fatal(err)
	}
	err = harness.Poll(tb.Context(), time.Minute, healthEvery, func(ctx context.Context) error {
		logs, lerr := c.Logs(ctx)
		if lerr != nil || !strings.Contains(logs, "listening") {
			return harness.NotYet(fmt.Errorf("not listening yet: %w", lerr))
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("the fake Sonarr and Radarr never listened: %v", err)
	}
	return c
}

// api sends method to path on Bazarr's API, from inside its container,
// with the API key and form, and returns the status and body.
func (l *library) api(ctx context.Context, method, path string, form url.Values) (status int, answer string, err error) {
	h := map[string]string{"X-API-KEY": l.key}
	req := ""
	if form != nil {
		h["Content-Type"] = "application/x-www-form-urlencoded"
		req = form.Encode()
	}
	return inHTTP(ctx, l.bazarr, method, "http://127.0.0.1:8080"+path, h, req)
}

// mustAPI is api, failing the test on any answer but want, and decoding a
// JSON body into v when v is not nil.
func (l *library) mustAPI(method, path string, form url.Values, want int, v any) {
	l.tb.Helper()
	status, body, err := l.api(l.tb.Context(), method, path, form)
	if err != nil || status != want {
		l.tb.Fatalf("%s %s: %d %s: %v, want %d", method, path, status, harness.Clip(body), err, want)
	}
	if v != nil {
		if err := json.Unmarshal([]byte(body), v); err != nil {
			l.tb.Fatalf("%s %s answered no JSON: %v: %s", method, path, err, harness.Clip(body))
		}
	}
}

// settings posts form to Bazarr's settings API, as its Settings pages
// save them.
func (l *library) settings(form url.Values) {
	l.tb.Helper()
	l.mustAPI(http.MethodPost, "/api/system/settings", form, http.StatusNoContent, nil)
}

// subtitle is one subtitles track or file Bazarr lists for an episode
// or a movie.
type subtitle struct {
	Code2   string  `json:"code2"`
	Path    *string `json:"path"`
	TrackID *int    `json:"embedded_track_id"`
	ID      int     `json:"id"`
}

// episodeSubtitles returns what Bazarr lists for the episode, and false
// while it lists no episode.
func (l *library) episodeSubtitles(ctx context.Context) ([]subtitle, bool, error) {
	return l.listed(ctx, fmt.Sprintf("/api/episodes?episodeid[]=%d", episodeID))
}

// movieSubtitles returns what Bazarr lists for the movie, and false while
// it lists no movie.
func (l *library) movieSubtitles(ctx context.Context) ([]subtitle, bool, error) {
	return l.listed(ctx, fmt.Sprintf("/api/movies?radarrid[]=%d", movieID))
}

func (l *library) listed(ctx context.Context, path string) ([]subtitle, bool, error) {
	status, body, err := l.api(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, false, err
	}
	if status != http.StatusOK {
		return nil, false, fmt.Errorf("GET %s: %d %s", path, status, harness.Clip(body))
	}
	var got struct {
		Data []struct {
			Subtitles []subtitle `json:"subtitles"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return nil, false, fmt.Errorf("GET %s answered no JSON: %w", path, err)
	}
	if len(got.Data) != 1 {
		return nil, false, nil
	}
	return got.Data[0].Subtitles, true, nil
}

// embedded is the languages of subs Bazarr lists as embedded tracks.
func embedded(subs []subtitle) []string {
	var langs []string
	for _, s := range subs {
		if s.Path == nil && s.TrackID != nil {
			langs = append(langs, s.Code2)
		}
	}
	slices.Sort(langs)
	return langs
}

// syncWithin bounds a sync with the fake Sonarr and Radarr: one series
// and one movie, each file probed once.
const syncWithin = 2 * time.Minute

// sync runs Bazarr's Sync with Sonarr and Sync with Radarr tasks, as the
// UI's Tasks page does, and waits until Bazarr lists the episode with
// want episode tracks and the movie with want movie tracks.
func (l *library) sync(wantEpisode, wantMovie []string) {
	l.tb.Helper()
	for _, id := range []string{"update_series", "update_movies"} {
		l.mustAPI(http.MethodPost, "/api/system/tasks", url.Values{"taskid": {id}}, http.StatusNoContent, nil)
	}
	l.waitTracks("the episode", l.episodeSubtitles, wantEpisode)
	l.waitTracks("the movie", l.movieSubtitles, wantMovie)
}

// waitTracks waits until list gives want as the embedded tracks' languages.
func (l *library) waitTracks(what string, list func(context.Context) ([]subtitle, bool, error), want []string) {
	l.tb.Helper()
	var last string
	err := harness.Poll(l.tb.Context(), syncWithin, healthEvery, func(ctx context.Context) error {
		subs, ok, err := list(ctx)
		switch {
		case err != nil:
			return harness.NotYet(err)
		case !ok:
			return harness.NotYet(errors.New("not listed yet"))
		}
		last = strings.Join(embedded(subs), ",")
		if last != strings.Join(want, ",") {
			return harness.NotYet(fmt.Errorf("embedded tracks %q in %s", last, harness.Clip(fmt.Sprintf("%+v", subs))))
		}
		return nil
	})
	if err != nil {
		l.tb.Fatalf("Bazarr never listed %s with the embedded tracks %v: %v", what, want, err)
	}
}

// TestSonarrRadarr is Bazarr connected to a Sonarr and a Radarr, here a
// fake of each, fakeArrCode, answering the calls Bazarr makes. Its Sync
// with Sonarr and Sync with Radarr tasks write the series, its episode,
// and the movie into Bazarr's database, which its API then lists, each
// file probed for its embedded subtitles.
func TestSonarrRadarr(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	l := newLibrary(tb, e, image, &libraryOptions{})
	l.sync([]string{"de", "en", "fr"}, []string{"es"})
	var series struct {
		Data []struct {
			ID    int    `json:"sonarrSeriesId"`
			Title string `json:"title"`
			Path  string `json:"path"`
		} `json:"data"`
	}
	l.mustAPI(http.MethodGet, "/api/series", nil, http.StatusOK, &series)
	var movies struct {
		Data []struct {
			ID    int    `json:"radarrId"`
			Title string `json:"title"`
			Path  string `json:"path"`
		} `json:"data"`
	}
	l.mustAPI(http.MethodGet, "/api/movies", nil, http.StatusOK, &movies)
	checks := harness.NewChecks(tb)
	harness.Equal(checks, "Bazarr lists the series Sonarr holds", fmt.Sprintf("[{%d Ünïcode Show %s}]", seriesID, showDir), fmt.Sprint(series.Data))
	harness.Equal(checks, "Bazarr lists the movie Radarr holds", fmt.Sprintf("[{%d Ünïcode Movie %s}]", movieID, movieFile), fmt.Sprint(movies.Data))
	logs, err := l.arrs.Logs(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	var made []string
	for _, line := range lines(logs) {
		if line != "listening" && !slices.Contains(made, line) {
			made = append(made, line)
		}
	}
	slices.Sort(made)
	harness.Equal(checks, "Bazarr made each call the fake answers, and no other but its two it does without", strings.Join(arrCalls, "\n"), strings.Join(made, "\n"))
}

// arrCalls are the calls Bazarr makes of Sonarr and Radarr at its start
// and a sync, method and path, as fakeArrCode prints them, sorted: each
// the fake answers, and two it answers 404 to, as Bazarr does without
// either. Bazarr asks for /api/system/status first, the path of Sonarr and
// Radarr before v3, and takes a 404 there for a v3 or later; and SignalR's
// negotiate, for
// the live feed, which Bazarr tries again in the background, its syncs
// running on their schedule meanwhile.
var arrCalls = []string{
	"radarr GET /api/v3/movie", "radarr GET /api/v3/qualityprofile", "radarr GET /api/v3/rootfolder", "radarr GET /api/v3/system/status", "radarr GET /api/v3/tag",
	"radarr GET unanswered /api/system/status", "radarr POST unanswered /signalr/messages/negotiate",
	"sonarr GET /api/v3/episode", "sonarr GET /api/v3/rootfolder", "sonarr GET /api/v3/series", "sonarr GET /api/v3/system/status", "sonarr GET /api/v3/tag",
	"sonarr GET unanswered /api/system/status", "sonarr POST unanswered /signalr/messages/negotiate",
}
