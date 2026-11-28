// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// startLacks are what Bazarr's log must never hold after a start in the
// image: the warning of a Python newer than Bazarr supports, a download of
// a tool from Bazarr's binaries repository, a tool it cannot find, and a
// write that failed.
var startLacks = []string{
	"Python version greater than", "bazarr-binaries", "BinaryNotFound", "Read-only file system", "Permission denied",
}

// TestStartsHealthy is a first start on an empty /config, under the
// contract: the shipped probe passes within the image's start period, and
// the engine itself then reports the container healthy. Bazarr's log
// holds none of startLacks. How long each took is logged, as the
// measure the start period is set from.
func TestStartsHealthy(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), configVolume(tb, e))
	begun := time.Now()
	c, err := e.Start(tb.Context(), tb, &spec)
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	err = waitHealthy(tb.Context(), c)
	probeTook := time.Since(begun)
	checks.True("the shipped probe passes within the start period, "+startPeriod.String(), err == nil && probeTook < startPeriod,
		probeTook.String()+": "+errString(err))
	if err != nil {
		return
	}
	key, err := apiKey(tb.Context(), c)
	if err != nil {
		tb.Fatal(err)
	}
	tb.hide(key)
	err = c.EngineHealthy(tb.Context(), startPeriod)
	engineTook := time.Since(begun)
	checks.True(e.Name()+" reports the container healthy", err == nil, errString(err))
	tb.Logf("%s: the shipped probe passed %s after the start, and %s reported it healthy %s after it", e.Name(), probeTook, e.Name(), engineTook)
	for _, needle := range startLacks {
		harness.LogLacks(tb, c, "Bazarr's log does not say "+needle, needle)
	}
}

// statusAuthor is how Bazarr reports the image's package_info, which
// the Containerfile writes: the version, then its PackageAuthor.
const statusAuthor = " by [divbast](https://github.com/divbast/bazarr-oci-image)"

// TestStatusReportsVersions asks Bazarr's system status, with the API key
// read from config.yaml: it reports the Bazarr version the Containerfile
// pins, the Python of the runtime image it pins, a 3.13, and the package
// version and author from the image's package_info. Without the key, the
// status is refused.
func TestStatusReportsVersions(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	s, key := serveBazarr(tb, e, image, configVolume(tb, e))
	bazarr, python := imageVersion(tb)
	checks := harness.NewChecks(tb)

	harness.StatusIs(tb, s, "GET /api/system/status without the API key is refused", http.StatusUnauthorized, "/api/system/status")
	var got struct {
		Data struct {
			Bazarr  string `json:"bazarr_version"`
			Package string `json:"package_version"`
			Python  string `json:"python_version"`
			Config  string `json:"bazarr_config_directory"`
		} `json:"data"`
	}
	getAPI(tb, s, key, "/api/system/status", &got)
	harness.Equal(checks, "Bazarr reports the version the Containerfile pins", bazarr, got.Data.Bazarr)
	harness.Equal(checks, "Bazarr reports the runtime image's Python", python, got.Data.Python)
	checks.True("that Python is a 3.13", regexp.MustCompile(`^3\.13\.\d+$`).MatchString(got.Data.Python), got.Data.Python)
	harness.Equal(checks, "Bazarr reports the image's package_info: its version and author", bazarr+statusAuthor, got.Data.Package)
	harness.Equal(checks, "Bazarr's config directory is /config", configDir, got.Data.Config)
}

// testCerts is a certificate authority no store trusts, and a server
// certificate it signed, each in PEM.
type testCerts struct {
	ca, cert, key string
}

// newTestCerts makes a new testCerts, valid for an hour, whose server
// certificate is for host: an IP address, or a DNS name.
func newTestCerts(tb testing.TB, host string) testCerts {
	tb.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "divbast acceptance test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		tb.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		tb.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{host}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		tb.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		tb.Fatal(err)
	}
	enc := func(kind string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	return testCerts{ca: enc("CERTIFICATE", caDER), cert: enc("CERTIFICATE", leafDER), key: enc("PRIVATE KEY", keyDER)}
}

// caCode is Python that runs Bazarr's own app/libs.py, so sys.path is as
// Bazarr sets it, with libs/ in front of the venv, then reads the system
// CA store as ssl's default context loads it, and where Bazarr's vendored
// certifi and requests find their bundle. It serves HTTPS on loopback
// with the certificate in sys.argv[2] and the key in sys.argv[3], signed
// by the CA in sys.argv[1], which nothing trusts, and asks it once through
// requests and once through urllib with each library's defaults, and once
// each with that CA given, as the control that the server answers. It
// prints what each gave, as JSON.
const caCode = `import json, os, runpy, ssl, sys, threading, urllib.request, http.server
runpy.run_path("/app/bazarr/app/libs.py")
import certifi, requests
out = {"x509_ca": ssl.create_default_context().cert_store_stats()["x509_ca"]}
out["certifi"] = os.path.realpath(certifi.where())
out["certifi_certs"] = open(certifi.where()).read().count("BEGIN CERTIFICATE")
out["requests"] = os.path.realpath(requests.certs.where())
for name, text in (("ca", sys.argv[1]), ("cert", sys.argv[2]), ("key", sys.argv[3])):
    with open(f"/tmp/{name}.pem", "w") as f:
        f.write(text)
class Answer(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"ok")
    def log_message(self, *args):
        pass
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Answer)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain("/tmp/cert.pem", "/tmp/key.pem")
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
threading.Thread(target=srv.serve_forever, daemon=True).start()
url = f"https://127.0.0.1:{srv.server_address[1]}/"
def outcome(call):
    try:
        return "answered %d" % call()
    except Exception as e:
        verify = isinstance(e, ssl.SSLCertVerificationError) or "CERTIFICATE_VERIFY_FAILED" in str(e)
        return "certificate refused" if verify else "%s: %s" % (type(e).__name__, e)
out["requests_default"] = outcome(lambda: requests.get(url, timeout=10).status_code)
out["requests_ca"] = outcome(lambda: requests.get(url, timeout=10, verify="/tmp/ca.pem").status_code)
out["urllib_default"] = outcome(lambda: urllib.request.urlopen(url, timeout=10).status)
ca_ctx = ssl.create_default_context(cafile="/tmp/ca.pem")
out["urllib_ca"] = outcome(lambda: urllib.request.urlopen(url, timeout=10, context=ca_ctx).status)
print(json.dumps(out))
`

// TestCABundle checks, in the image's Python with sys.path as Bazarr sets
// it, under the contract and with no network, that the system CA store
// ssl's default context loads, which ga4mp's urllib uses, holds CAs; that
// Bazarr's vendored certifi finds its bundle in libs/, with certificates
// in it, and requests uses that bundle; and that both requests and urllib,
// left to their defaults, refuse an HTTPS server whose certificate no
// store trusts, with a certificate error, while each reaches it once given
// its CA.
func TestCABundle(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	certs := newTestCerts(t, "127.0.0.1")
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize),
		Entrypoint: []string{venvPython}, Args: []string{"-c", caCode, certs.ca, certs.cert, certs.key},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	harness.Equal(checks, "the venv's Python exits 0", 0, res.Code)
	checks.True("nothing on stderr", len(res.Stderr) == 0, string(res.Stderr))
	var got struct {
		X509CA          int    `json:"x509_ca"`
		Certifi         string `json:"certifi"`
		CertifiCerts    int    `json:"certifi_certs"`
		Requests        string `json:"requests"`
		RequestsDefault string `json:"requests_default"`
		RequestsCA      string `json:"requests_ca"`
		URLlibDefault   string `json:"urllib_default"`
		URLlibCA        string `json:"urllib_ca"`
	}
	if err = json.Unmarshal(res.Stdout, &got); err != nil {
		t.Fatalf("the output is no JSON: %v: %s", err, res.Stdout)
	}
	checks.True("the system CA store, which ssl's default context loads, holds CAs", got.X509CA > 0, "x509_ca "+strconv.Itoa(got.X509CA))
	harness.Equal(checks, "certifi's bundle is libs' copy", "/app/libs/certifi/cacert.pem", got.Certifi)
	checks.True("certifi's bundle holds certificates", got.CertifiCerts > 0, strconv.Itoa(got.CertifiCerts))
	harness.Equal(checks, "requests' bundle is certifi's", got.Certifi, got.Requests)
	harness.Equal(checks, "requests refuses the untrusted certificate", "certificate refused", got.RequestsDefault)
	harness.Equal(checks, "requests reaches the server once given its CA", "answered 200", got.RequestsCA)
	harness.Equal(checks, "urllib refuses the untrusted certificate", "certificate refused", got.URLlibDefault)
	harness.Equal(checks, "urllib reaches the server once given its CA", "answered 200", got.URLlibCA)
}
