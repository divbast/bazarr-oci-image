// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// The archive fixtures' members: the episode's English subtitles, and a
// second file before them, so that a solid archive must be read through
// the first to reach them.
const (
	pilotMember  = "S01E01 – Pilot.en.srt"
	secondMember = "S01E02 – Second.de.srt"
)

// rarCode is Python that reads /fixtures/subs.rar as Bazarr's providers
// read a downloaded archive: with rarfile set up as Bazarr's init.py sets
// it up when unrar is on PATH, then subliminal_patch's
// get_archive_from_bytes and get_subtitle_from_archive, for episode 1,
// as a provider asks for an episode's subtitles. It runs Bazarr's own
// app/libs.py first, so each package is Bazarr's vendored one. It prints,
// as JSON, the archive's kind, its members, whether it is RAR5 and solid,
// and the subtitles it gave.
const rarCode = `import json, runpy, shutil
runpy.run_path("/app/bazarr/app/libs.py")
import rarfile
from subliminal_patch.providers.utils import get_archive_from_bytes, get_subtitle_from_archive
rarfile.UNRAR_TOOL = shutil.which("unrar")
rarfile.UNAR_TOOL = None
rarfile.SEVENZIP_TOOL = None
rarfile.tool_setup(unrar=True, unar=False, bsdtar=False, sevenzip=False, force=True)
archive = get_archive_from_bytes(open("/fixtures/subs.rar", "rb").read())
print(json.dumps({
    "kind": type(archive).__name__, "members": archive.namelist(),
    "rar5": archive._file_parser.__class__.__name__ == "RAR5Parser", "solid": archive.is_solid(),
    "tool": rarfile.UNRAR_TOOL, "subtitles": get_subtitle_from_archive(archive, episode=1).decode(),
}))
`

// sevenZipCode is Python that reads /fixtures/subs.7z as Bazarr's
// subsunacs provider reads a downloaded 7z archive, the one provider that
// takes them: is_7zfile, then py7zr's SevenZipFile and readall, Bazarr's
// vendored py7zr each. It prints, as JSON, whether py7zr knew it for a 7z
// archive, its members, and the episode's subtitles in it.
const sevenZipCode = `import io, json, runpy, sys
runpy.run_path("/app/bazarr/app/libs.py")
from py7zr import is_7zfile, SevenZipFile
stream = io.BytesIO(open("/fixtures/subs.7z", "rb").read())
is7z = stream.seek(0) == 0 and is_7zfile(stream)
files = SevenZipFile(stream).readall()
print(json.dumps({"is7z": is7z, "members": sorted(files), "subtitles": files[sys.argv[1]].read().decode()}))
`

// readArchive runs code, as the image's user under the contract, with no
// network, and the fixtures' folder read-only at /fixtures, and decodes
// what it prints into v.
func readArchive(t *testing.T, code string, v any, args ...string) {
	t.Helper()
	e, image := underTest(t)
	abs, err := filepath.Abs(filepath.Join(fixturesDir, "Ünïcode Show"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Mounts:     []harness.Mount{{Source: abs, Target: "/fixtures", ReadOnly: true}},
		Entrypoint: []string{venvPython}, Args: append([]string{"-c", code}, args...),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != 0 {
		t.Fatalf("the venv's Python exits %d: %s", res.Code, harness.Clip(string(res.Stderr)))
	}
	if err = json.Unmarshal(res.Stdout, v); err != nil {
		t.Fatalf("the output is no JSON: %v: %s", err, res.Stdout)
	}
}

// TestRarArchive extracts the episode's subtitles from subs.rar, a solid
// RAR5 archive with a second file before them, as Bazarr's providers do
// (see rarCode): rarfile reads the archive's headers, and runs the
// image's unrar for the solid stream. The subtitles are the episode's,
// every cue as cues.tsv has it.
func TestRarArchive(t *testing.T) {
	t.Parallel()
	var got struct {
		Kind, Tool, Subtitles string
		Members               []string
		RAR5, Solid           bool
	}
	readArchive(t, rarCode, &got)
	checks := harness.NewChecks(t)
	harness.Equal(checks, "subliminal_patch reads it as a RAR archive", "RarFile", got.Kind)
	harness.Equal(checks, "rarfile runs the image's unrar", "/usr/local/bin/unrar", got.Tool)
	checks.True("it is a solid RAR5 archive", got.RAR5 && got.Solid, "")
	harness.Equal(checks, "it holds the second episode's file, then the first's", secondMember+", "+pilotMember, strings.Join(got.Members, ", "))
	harness.Equal(checks, "the subtitles extracted are the episode's, every cue as it was",
		strings.Join(cueTexts(readCues(t), "en"), "\n"), strings.Join(subtitleTexts(got.Subtitles), "\n"))
}

// Test7zArchive extracts the episode's subtitles from subs.7z as Bazarr's
// subsunacs provider does (see sevenZipCode), with Bazarr's pure-Python
// py7zr, which needs the standard library's lzma for the archive's LZMA2
// stream. The subtitles are the episode's, every cue as cues.tsv has it.
func Test7zArchive(t *testing.T) {
	t.Parallel()
	var got struct {
		Is7z      bool
		Members   []string
		Subtitles string
	}
	readArchive(t, sevenZipCode, &got, pilotMember)
	checks := harness.NewChecks(t)
	checks.True("py7zr knows it for a 7z archive", got.Is7z, "")
	harness.Equal(checks, "it holds both episodes' files", pilotMember+", "+secondMember, strings.Join(got.Members, ", "))
	harness.Equal(checks, "the subtitles extracted are the episode's, every cue as it was",
		strings.Join(cueTexts(readCues(t), "en"), "\n"), strings.Join(subtitleTexts(got.Subtitles), "\n"))
}
