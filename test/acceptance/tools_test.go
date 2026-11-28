// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"strings"
	"testing"

	"github.com/divbast/ci/harness"
)

// TestToolsOnPath asks the image's Python where the four programs Bazarr
// runs are: ffmpeg and ffprobe for its subtitle sync and media probing,
// unrar for archives and mediainfo for knowit. Each is found by name, on
// the PATH Bazarr itself searches, so a tool in the wrong directory fails
// here, not at Bazarr's first use of it.
func TestToolsOnPath(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	const code = `import shutil; print(shutil.which('ffmpeg'), shutil.which('ffprobe'), shutil.which('unrar'), shutil.which('mediainfo'))`
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: []string{"-c", code},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	harness.Equal(checks, "each tool is where the image puts it",
		"/usr/local/bin/ffmpeg /usr/local/bin/ffprobe /usr/local/bin/unrar /usr/local/bin/mediainfo\n", string(res.Stdout))
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
}

// TestToolsRun runs each tool as Bazarr does, under the contract's
// confinement: the programs print their versions, and MediaInfoLib loads
// through ctypes from the directory knowit looks in, so a library a tool
// links and the image lacks fails here.
func TestToolsRun(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	const code = `import ctypes, subprocess
for argv in (["ffmpeg", "-version"], ["ffprobe", "-version"], ["mediainfo", "--Version"]):
    out = subprocess.run(argv, capture_output=True, text=True, check=True).stdout
    print(argv[0], out.splitlines()[0])
banner = subprocess.run(["unrar"], capture_output=True, text=True, check=False).stdout
print("unrar", banner.strip().splitlines()[0])
lib = ctypes.CDLL("/usr/local/mediainfo/lib/libmediainfo.so.0")
print("libmediainfo loaded", lib is not None)
`
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: []string{"-c", code},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	out := string(res.Stdout)
	for _, want := range []string{"ffmpeg ffmpeg version ", "ffprobe ffprobe version ", "unrar UNRAR ", "mediainfo MediaInfo Command line", "libmediainfo loaded True"} {
		checks.True("the output has "+want, strings.Contains(out, want), out)
	}
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
}

// TestSBOMListsTools reads the SBOM the image declares, which divbast/ci's
// scan reads through the image's label, and checks that it lists each tool
// the image copied from native-tools, with a version and a cpe or purl a
// scanner can match it by, and the path it sits at: unrar, FFmpeg, and
// MediaInfo with the MediaInfoLib and ZenLib it is built from.
func TestSBOMListsTools(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	const code = `import json
doc = json.load(open("/usr/local/share/divbast/sbom.cdx.json"))
for c in doc["components"]:
    paths = [p["value"] for p in c.get("properties", []) if p["name"] == "path"]
    print(c["name"], c.get("version", ""), "id" if (c.get("cpe") or c.get("purl")) else "NOID", ",".join(paths))
`
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: []string{"-c", code},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	out := string(res.Stdout)
	checks.True("no component lacks a cpe and a purl", !strings.Contains(out, " NOID "), out)
	for _, name := range []string{"unrar", "ffmpeg", "mediainfo", "mediainfolib", "zenlib"} {
		found := false
		for line := range strings.SplitSeq(out, "\n") {
			f := strings.Fields(line)
			if len(f) >= 3 && strings.EqualFold(f[0], name) && f[1] != "id" {
				found = true
			}
		}
		checks.True("the SBOM lists "+name+" with a version", found, out)
	}
	checks.True("unrar is at its path", strings.Contains(out, "/usr/local/bin/unrar"), out)
	checks.True("ffmpeg is at its path", strings.Contains(out, "/usr/local/bin/ffmpeg"), out)
	checks.True("mediainfo is at its path", strings.Contains(out, "/usr/local/bin/mediainfo"), out)
}
