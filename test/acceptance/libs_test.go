// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/divbast/ci/harness"
)

// uvLock is the image's uv.lock, from this package's directory: its
// dependency group vendored holds the releases that replace upstream's
// copies in Bazarr's libs/, which the build exports as vendored.lock.
const uvLock = "../../uv.lock"

// replaced are the packages the vendored group holds, by their normalised
// names: the six whose copies in Bazarr 1.6.2's libs/ the scan reports
// advisories against, with a release that fixes them.
var replaced = []string{"certifi", "dnspython", "msgpack", "oauthlib", "soupsieve", "urllib3"}

// vendoredPins returns the version uv.lock holds of each package in the
// project's dependency group vendored, by its name.
func vendoredPins(t *testing.T) map[string]string {
	t.Helper()
	var lock struct {
		Package []struct {
			Name    string `toml:"name"`
			Version string `toml:"version"`
			Source  struct {
				Virtual string `toml:"virtual"`
			} `toml:"source"`
			Groups map[string][]struct {
				Name string `toml:"name"`
			} `toml:"dev-dependencies"`
		} `toml:"package"`
	}
	if _, err := toml.DecodeFile(uvLock, &lock); err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	var group []string
	for _, p := range lock.Package {
		versions[p.Name] = p.Version
		if p.Source.Virtual == "." {
			for _, d := range p.Groups["vendored"] {
				group = append(group, d.Name)
			}
		}
	}
	pins := map[string]string{}
	for _, name := range group {
		pins[name] = versions[name]
	}
	return pins
}

// libsCode runs Bazarr's own app/libs.py, so sys.path is as Bazarr sets
// it, with libs/ in front of the venv, then imports each package Bazarr
// reaches the six through, and prints, as JSON, what importlib.metadata
// reads in libs/ of each of the six, where each was imported from, and
// what each use below gave.
const libsCode = `import importlib.metadata as md, importlib.util, json, os, runpy, sys
runpy.run_path("/app/bazarr/app/libs.py")
import bs4, certifi, dns.resolver, msgpack, oauthlib, requests, requests_oauthlib, soupsieve, urllib3
from signalrcore.protocol.messagepack_protocol import MessagePackHubProtocol
out = {"uid": os.getuid(), "dists": {}, "files": {}, "direct_url": {}}
for name in sys.argv[1:]:
    out["dists"][name] = [d.version for d in md.distributions(name=name, path=["/app/libs"])]
    out["files"][name] = os.path.realpath(md.distribution(name).locate_file(""))
    out["direct_url"][name] = md.distribution(name).read_text("direct_url.json") is not None
for mod in (bs4, certifi, dns, msgpack, oauthlib, requests, requests_oauthlib, soupsieve, urllib3):
    out["files"][mod.__name__ + " module"] = os.path.dirname(os.path.dirname(os.path.realpath(mod.__file__)))
out["where"] = os.path.realpath(certifi.where())
out["requests_where"] = os.path.realpath(requests.certs.where())
out["msgpack_impl"] = msgpack.Packer.__module__
out["msgpack_c"] = importlib.util.find_spec("msgpack._cmsgpack") is not None
out["msgpack_round_trip"] = msgpack.unpackb(msgpack.packb({"a": [1, 2]})) == {"a": [1, 2]}
out["select"] = bs4.BeautifulSoup('<p class="a">x</p><p>y</p>', "html.parser").select("p.a")[0].text
out["resolver"] = type(dns.resolver.Resolver(configure=False)).__name__
auth_url, _ = requests_oauthlib.OAuth2Session("client").authorization_url("https://example.invalid/auth")
out["oauth"] = auth_url.startswith("https://example.invalid/auth?response_type=code&client_id=client")
out["signalr"] = MessagePackHubProtocol.__name__
print(json.dumps(out))
`

// TestVendoredLibsPatched checks, in the image's Python with sys.path as
// Bazarr sets it, that each of the six packages uv.lock's vendored group
// holds is in libs/ at uv.lock's version alone, as importlib.metadata
// reads it, and is what imports; that the packages Bazarr reaches them
// through import and work with them, requests' bundle being certifi's,
// beautifulsoup4's CSS selectors soupsieve's, and requests-oauthlib's
// OAuth 2 flow oauthlib's; that msgpack is its pure-Python fallback, with
// no C extension; and that no .dist-info of the six holds the
// direct_url.json pip writes, naming the wheel's path in the build.
func TestVendoredLibsPatched(t *testing.T) {
	t.Parallel()
	pins := vendoredPins(t)
	checks := harness.NewChecks(t)
	checks.True("uv.lock's vendored group holds the six alone", len(pins) == len(replaced), fmt.Sprint(pins))
	e, image := underTest(t)
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: append([]string{"-OO", "-c", libsCode}, replaced...),
	})
	if err != nil {
		t.Fatal(err)
	}
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
	var got struct {
		UID              int
		Dists            map[string][]string
		Files            map[string]string
		DirectURL        map[string]bool `json:"direct_url"`
		Where            string
		RequestsWhere    string `json:"requests_where"`
		MsgpackImpl      string `json:"msgpack_impl"`
		MsgpackC         bool   `json:"msgpack_c"`
		MsgpackRoundTrip bool   `json:"msgpack_round_trip"`
		Select, Resolver string
		OAuth            bool
		Signalr          string
	}
	if err = json.Unmarshal(res.Stdout, &got); err != nil {
		t.Fatalf("the output is no JSON: %v: %s", err, res.Stdout)
	}
	harness.Equal(checks, "it runs as the image's user", 65532, got.UID)
	for _, name := range replaced {
		pin, ok := pins[name]
		checks.True("uv.lock's vendored group holds "+name, ok && pin != "", pin)
		harness.Equal(checks, "libs holds "+name+" at uv.lock's version alone", pin, strings.Join(got.Dists[name], ", "))
		harness.Equal(checks, name+"'s metadata is libs'", "/app/libs", got.Files[name])
		checks.True(name+"'s .dist-info has no direct_url.json, as the release PyPI serves has none", !got.DirectURL[name], "")
	}
	for _, mod := range []string{"bs4", "certifi", "dns", "msgpack", "oauthlib", "requests", "requests_oauthlib", "soupsieve", "urllib3"} {
		harness.Equal(checks, mod+" imports from libs", "/app/libs", got.Files[mod+" module"])
	}
	checks.True("certifi's bundle is libs' copy", strings.HasPrefix(got.Where, "/app/libs/certifi/"), got.Where)
	harness.Equal(checks, "requests' bundle is certifi's", got.Where, got.RequestsWhere)
	harness.Equal(checks, "msgpack is its pure-Python fallback", "msgpack.fallback", got.MsgpackImpl)
	checks.True("msgpack has no C extension", !got.MsgpackC, "")
	checks.True("msgpack packs and unpacks", got.MsgpackRoundTrip, "")
	harness.Equal(checks, "beautifulsoup4 selects through soupsieve", "x", got.Select)
	harness.Equal(checks, "dnspython makes a resolver", "Resolver", got.Resolver)
	checks.True("requests-oauthlib builds an OAuth 2 URL through oauthlib", got.OAuth, "")
	harness.Equal(checks, "signalrcore's MessagePack protocol imports", "MessagePackHubProtocol", got.Signalr)
}
