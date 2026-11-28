// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/divbast/ci/harness"
)

// localeCode is Python that sets the locale from the environment, as
// every C program the image runs does at its start, and prints, as JSON,
// the locale it got, the C library's charset for it, and what the
// mediainfo program, run in that environment, makes of the episode's MKV
// at its path that is not ASCII: the tracks it found, by type.
const localeCode = `import json, locale, subprocess
out = {}
try:
    out["locale"] = locale.setlocale(locale.LC_ALL, "")
except locale.Error as e:
    out["locale"] = "refused: %s" % e
out["codeset"] = locale.nl_langinfo(locale.CODESET)
r = subprocess.run(["mediainfo", "--Output=JSON", "/fixtures/S01E01 – Pilot.mkv"], capture_output=True, text=True)
media = (json.loads(r.stdout) if r.stdout.strip() else {}).get("media") or {}
out["tracks"] = [t["@type"] for t in media.get("track", [])]
print(json.dumps(out))
`

// TestUTF8Locale checks that the locale the image's LC_ALL names,
// C.UTF-8, is one the C library has, under the contract: the image's
// Python sets it and gets UTF-8 as the C library's charset, and the
// mediainfo program, which reads a path through that charset, opens the
// episode's MKV in "Ünïcode Show" and finds its video, audio and three
// text tracks. Without the locale, setlocale refuses it, every C program
// falls back to ASCII, and MediaInfo and unrar cannot open a path, or an
// archive member, whose name is not ASCII.
func TestUTF8Locale(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	abs, err := filepath.Abs(filepath.Join(fixturesDir, "Ünïcode Show"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Mounts:     []harness.Mount{{Source: abs, Target: "/fixtures", ReadOnly: true}},
		Entrypoint: []string{venvPython}, Args: []string{"-c", localeCode},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	var got struct {
		Locale, Codeset string
		Tracks          []string
	}
	if err = json.Unmarshal(res.Stdout, &got); err != nil {
		t.Fatalf("the output is no JSON: %v: %s", err, res.Stdout)
	}
	harness.Equal(checks, "the C library sets the locale LC_ALL names", "C.UTF-8", got.Locale)
	harness.Equal(checks, "its charset is UTF-8", "UTF-8", got.Codeset)
	harness.Equal(checks, "mediainfo opens the episode's MKV at its path that is not ASCII",
		"[General Video Audio Text Text Text]", fmt.Sprint(got.Tracks))
}
