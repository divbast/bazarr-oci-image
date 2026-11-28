// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"testing"

	"github.com/divbast/ci/harness"
)

// venvPython is the Python the app runs on, in the venv the build makes.
const venvPython = "/app/venv/bin/python3"

// TestCompiledImports imports, from the venv, every package the image
// builds from source: numpy, lxml, Pillow, webrtcvad and psycopg2, under
// the contract's confinement and with no network. Each loads its own
// shared objects and the system libraries they link, so a library the
// image does not ship fails the import here rather than when Bazarr first
// needs it. setuptools, which Bazarr's start-up check imports, is in the
// venv too.
func TestCompiledImports(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython},
		Args:       []string{"-c", "import numpy, lxml.etree, PIL.Image, webrtcvad, psycopg2, setuptools; print('ok')"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	harness.Equal(checks, "every compiled package imports", "ok\n", string(res.Stdout))
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
}

// TestPillowCodecs checks, in the image, that Pillow has every codec the
// libraries the image ships give it: JPEG, JPEG 2000, TIFF, zlib (PNG),
// WebP, AVIF, FreeType, Raqm's text layout and Little CMS. Each loads its
// library only when asked, so an import alone would not find one missing.
func TestPillowCodecs(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	const code = `from PIL import features
for f in ("jpg", "jpg_2000", "libtiff", "zlib", "webp", "avif", "freetype2", "raqm", "littlecms2"):
    print(f, features.check(f))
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
	harness.Equal(checks, "Pillow has every codec",
		"jpg True\njpg_2000 True\nlibtiff True\nzlib True\nwebp True\navif True\nfreetype2 True\nraqm True\nlittlecms2 True\n", string(res.Stdout))
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
}
