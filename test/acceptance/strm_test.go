// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// The .strm the episode's file is in TestStrmHTTPS, and the host it
// streams from: the fake Sonarr and Radarr's container, which serves
// /media over HTTPS, under a name Bazarr's /etc/hosts gives it.
const (
	strmFile  = "S01E01 – Pilot.strm"
	mediaHost = "media.test"
	testCA    = "test-ca.pem"
)

// strmLibrary starts a library whose episode is strmFile, with Bazarr's
// .strm support on, pointing at the episode's MKV over HTTPS, served
// with a certificate certs' CA signed. env is added to Bazarr's.
func strmLibrary(tb *redactor, e harness.Engine, image string, certs testCerts, env map[string]string) *library {
	tb.Helper()
	stream := (&url.URL{Scheme: "https", Host: fmt.Sprintf("%s:%d", mediaHost, httpsPort), Path: "/Ünïcode Show/S01E01 – Pilot.mkv"}).String()
	return newLibrary(tb, e, image, &libraryOptions{
		settings: []string{"  enable_strm_support: true"},
		env:      env,
		files:    map[string]string{testCA: certs.ca},
		media:    map[string]string{"Ünïcode Show/" + strmFile: stream + "\n"},
		arrEnv:   map[string]string{"EPISODE_FILE": strmFile, "TLS_CERT": certs.cert, "TLS_KEY": certs.key},
		hosts:    []string{mediaHost},
	})
}

// ffprobeStream is Python that runs ffprobe, as the image's user, on the
// URL in the .strm file sys.argv[1], and prints what it wrote to stderr,
// and its exit status.
const ffprobeStream = `import subprocess, sys
url = open(sys.argv[1]).read().strip()
r = subprocess.run(["ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", url], capture_output=True, text=True)
print(r.returncode)
print(r.stdout.strip().replace("\n", ","))
print(r.stderr.strip())
`

// TestStrmHTTPS is an episode whose file is a .strm, pointing at an HTTPS
// server whose certificate a throwaway CA signed, with Bazarr's .strm
// support on. Bazarr probes the URL with ffprobe, through the image's
// FFmpeg, whose TLS is OpenSSL's, verifying certificates: with the
// system's CAs alone, the probe is refused on certificate verification,
// as Bazarr's log and ffprobe itself say, and Bazarr lists no embedded
// track. With that CA named by SSL_CERT_FILE, for that container alone,
// the probe passes, and Bazarr lists the MKV's three tracks.
func TestStrmHTTPS(t *testing.T) {
	t.Parallel()
	underTest(t)
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		e, image := underTest(t)
		tb := redacting(t)
		l := strmLibrary(tb, e, image, newTestCerts(tb, mediaHost), nil)
		l.sync(nil, []string{"es"})
		strm := showDir + "/" + strmFile
		l.waitLog("Bazarr's analysis says the probe failed", "BAZARR ffprobe cannot analyze this video file "+strm)
		out, err := inPython(tb.Context(), l.bazarr, "", ffprobeStream, strm)
		if err != nil {
			tb.Fatal(err)
		}
		status, rest, _ := strings.Cut(out, "\n")
		checks := harness.NewChecks(tb)
		checks.True("ffprobe fails", strings.TrimSpace(status) != "0", out)
		checks.True("on certificate verification", strings.Contains(rest, "certificate verify failed"), out)
		tb.Logf("ffprobe, run as Bazarr runs it, says: %s", strings.TrimSpace(rest))
	})
	t.Run("trusted", func(t *testing.T) {
		t.Parallel()
		e, image := underTest(t)
		tb := redacting(t)
		l := strmLibrary(tb, e, image, newTestCerts(tb, mediaHost), map[string]string{"SSL_CERT_FILE": configDir + "/" + testCA})
		l.sync([]string{"de", "en", "fr"}, []string{"es"})
		logs, err := l.arrs.Logs(tb.Context())
		if err != nil {
			tb.Fatal(err)
		}
		harness.Contains(tb, "ffprobe fetched the MKV over HTTPS", `"GET /%C3%9Cn%C3%AFcode%20Show/S01E01%20%E2%80%93%20Pilot.mkv HTTP/1.1" 200`, logs)
	})
}

// waitLog waits, for as long as a sync may take, until Bazarr's log
// holds needle.
func (l *library) waitLog(what, needle string) {
	l.tb.Helper()
	err := harness.Poll(l.tb.Context(), syncWithin, healthEvery, func(ctx context.Context) error {
		logs, err := l.bazarr.Logs(ctx)
		if err != nil {
			return harness.NotYet(err)
		}
		if !strings.Contains(logs, needle) {
			return harness.NotYet(errors.New("not in the log yet"))
		}
		return nil
	})
	harness.NewChecks(l.tb).True(what, err == nil, needle+": "+errString(err))
}
