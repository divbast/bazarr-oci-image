// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// refuseWithin bounds a start that must stop before Bazarr does, so that
// one that hangs still fails. It is generous on purpose: what a refusal
// proves is what happens, not how fast, and the engine's own record of a
// container's exit can lag seconds behind PID 1's under the suite's load.
const refuseWithin = 30 * time.Second

// cleanupWithin bounds the engine's own cleanup of a container that
// ended.
const cleanupWithin = 10 * time.Second

// bazarrStarted is the first line Bazarr's launcher prints when it really
// starts. A refusal comes before it, so it is never in a refusal's log.
const bazarrStarted = "Bazarr starting child process with PID "

// refusal runs spec, detached, with the engine told never to restart it,
// and checks it exits non-zero within refuseWithin, printing exactly one
// line, which matches want, and not bazarrStarted, so Bazarr never started;
// and that the engine then has it exited, once it has cleaned up after it,
// never started again.
func refusal(tb testing.TB, e harness.Engine, spec *harness.RunSpec, want *regexp.Regexp) {
	tb.Helper()
	spec.Network, spec.HealthCmd = "none", nil
	spec.Extra = append(engineLogs(e), "--restart", "no")
	c, err := e.Start(tb.Context(), tb, spec)
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	code, err := c.WaitExit(tb.Context(), refuseWithin)
	if err != nil {
		tb.Fatal(err)
	}
	checks.True("the start exits non-zero", code != 0, strconv.Itoa(code))
	logs, err := c.Logs(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	got := lines(logs)
	checks.True("it prints one line, "+want.String(), len(got) == 1 && want.MatchString(got[0]), harness.Clip(logs))
	checks.True("Bazarr never started: its log has no "+strconv.Quote(bazarrStarted), !strings.Contains(logs, bazarrStarted), harness.Clip(logs))
	// Podman has a container that ended "stopped" until its cleanup
	// process has unmounted it, and "exited" after
	var state string
	err = harness.Poll(tb.Context(), cleanupWithin, healthEvery, func(ctx context.Context) error {
		in, ierr := c.Inspect(ctx)
		if ierr != nil {
			return ierr
		}
		if state = in.State.Status; state != "exited" {
			return harness.NotYet(errors.New("the engine has it " + state))
		}
		return nil
	})
	checks.True("the engine has it exited", err == nil, state+" "+errString(err))
	st, err := stateOf(tb.Context(), e, c)
	if err != nil {
		tb.Fatal(err)
	}
	harness.Equal(checks, "the engine never started it again", 0, st.RestartCount)
}

// notWritable is the one line PID 1 prints when /config cannot be
// written, the write check's random name aside, for the error it met.
func notWritable(reason string) *regexp.Regexp {
	return regexp.MustCompile(`^divbast-bazarr: /config is not writable by uid 65532: open /config/\.divbast-write-check-[0-9]+: ` + reason + `$`)
}

// otherImageYAML is a config.yaml as another image leaves it, which a user
// carries over with its directory.
const otherImageYAML = "general:\n  ip: '*'\n  port: 6767\n  base_url: ''\nauth:\n  type: None\n"

// TestForeignOwnedConfig is a /config another image left owned by uid
// 1000, mode 0755, with its config.yaml in it: under --restart no, the
// start stops before Bazarr starts, non-zero, with one line naming /config
// and the uid that cannot write it, and does not start again.
func TestForeignOwnedConfig(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	vol := configVolume(t, e)
	prepare(t, e, image, vol, "import os\nos.makedirs('/config/config')\n"+
		"open('/config/config/config.yaml', 'w').write('''"+otherImageYAML+"''')\n"+
		"for d, _, fs in os.walk('/config'):\n    for p in [d] + [os.path.join(d, f) for f in fs]: os.chown(p, 1000, 1000)\n"+
		"os.chmod('/config', 0o755)\n")
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
	refusal(t, e, &spec, notWritable("permission denied"))
}

// foreignEntry is the one line PID 1 prints when /config is uid 65532's
// but its config/ folder, the first Bazarr writes, another user's.
const foreignEntry = "divbast-bazarr: /config/config cannot be written by uid 65532 (permission denied). " +
	"Bazarr writes everything in /config, so give it, and everything in it, to uid 65532: " +
	"chown -R 65532:65532 <dir> as root, for the folder <dir> mounted there"

// TestForeignOwnedEntries is a /config another image left owned by uid
// 911, as LinuxServer's images run Bazarr, with its settings, database
// and log in it, of which a user gave only the top folder to uid 65532:
// Bazarr would start, then stop on its first write in config/, again at
// each restart. Instead, under --restart no, the start stops
// before Bazarr starts, non-zero, with one line naming config/ and saying
// what to do, and does not start again.
func TestForeignOwnedEntries(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	vol := configVolume(t, e)
	prepare(t, e, image, vol, "import os\nfor d in ('config', 'db', 'log'): os.makedirs('/config/' + d)\n"+
		"open('/config/config/config.yaml', 'w').write('''"+otherImageYAML+"''')\n"+
		"open('/config/db/bazarr.db', 'w').close()\nopen('/config/log/bazarr.log', 'w').close()\n"+
		"for d, _, fs in os.walk('/config'):\n    for p in [d] + [os.path.join(d, f) for f in fs]: os.chown(p, 911, 911)\n"+
		"os.chown('/config', 65532, 65532)\nos.chmod('/config', 0o755)\n")
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
	refusal(t, e, &spec, regexp.MustCompile(`^`+regexp.QuoteMeta(foreignEntry)+`$`))
}

// TestReadOnlyConfig is a /config that cannot be written at all: a volume
// mounted read-only, and no volume, which leaves the image's own /config,
// on its read-only root. Each start stops before Bazarr starts, non-zero,
// with one line naming /config, and does not start again.
func TestReadOnlyConfig(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	t.Run("read-only volume", func(t *testing.T) {
		t.Parallel()
		vol := configVolume(t, e)
		vol.ReadOnly = true
		spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
		refusal(t, e, &spec, notWritable("read-only file system"))
	})
	t.Run("no volume", func(t *testing.T) {
		t.Parallel()
		spec := bazarrSpec(e, image, harness.Contract(tmpfsSize))
		refusal(t, e, &spec, notWritable("read-only file system"))
	})
}

// carriedYAML is a config.yaml carried over from another install, which
// listens on loopback alone, on Bazarr's own port, under a base URL
// written with a slash at both ends.
const carriedYAML = "general:\n  ip: 127.0.0.1\n  port: 6767\n  base_url: /bazarr/\n"

// loopbackOnly is the one line the shipped probe prints while Bazarr
// listens on loopback alone.
const loopbackOnly = "listen: 8080 is not listened on every address: Bazarr listens on it only on loopback (127.0.0.1), " +
	"so nothing outside the container reaches it. It must listen on every address: set general.ip in config.yaml, " +
	"or the address in Bazarr's general settings, to * or 0.0.0.0, and restart the container"

// writeConfigCode is Python that writes sys.argv[1] as Bazarr's
// config.yaml, owned by uid 65532, as a user who carried their settings
// over and gave them to the image's user leaves it.
const writeConfigCode = `import os, sys
os.makedirs("/config/config", exist_ok=True)
open("/config/config/config.yaml", "w").write(sys.argv[1])
for p in ("/config", "/config/.prepared", "/config/config", "/config/config/config.yaml"):
    os.chown(p, 65532, 65532)
`

// carryOver is a new /config volume holding text as config.yaml.
func carryOver(tb testing.TB, e harness.Engine, image, text string) harness.Mount {
	tb.Helper()
	vol := configVolume(tb, e)
	res, err := e.Run(tb.Context(), tb, &harness.RunSpec{
		Image: image, Network: "none", Confine: asRoot, Mounts: []harness.Mount{vol},
		Entrypoint: []string{venvPython},
		Args:       []string{"-I", "-c", "open('/config/.prepared', 'w').close()\n" + writeConfigCode, text},
	})
	if err != nil || res.Code != 0 {
		tb.Fatalf("writing config.yaml: %v, exit %d: %s", err, res.Code, res.Stderr)
	}
	return vol
}

// TestCarriedOverConfig is a config.yaml carried over from another
// install, carriedYAML. Bazarr serves on 8080 all the same, since the
// image's --port wins over the port it names, and nothing listens on
// 6767; but on loopback alone, so the shipped probe stays unhealthy,
// with the line that says what to change, and nothing outside the
// container reaches it. Once the address is set to * through Bazarr's own
// settings, as that line says, and the container restarted, Bazarr is
// healthy, and answers from outside at /bazarr/api/system/ping.
func TestCarriedOverConfig(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	ctx := tb.Context()
	vol := carryOver(tb, e, image, carriedYAML)
	s, err := e.StartServing(ctx, tb, &harness.ServeSpec{
		Run:       bazarrSpec(e, image, harness.Contract(tmpfsSize), vol),
		AppPort:   appPort,
		ReadyPath: "/bazarr" + pingPath,
	})
	if err != nil {
		tb.Fatal(err)
	}
	checks := harness.NewChecks(tb)
	loopPing := "http://127.0.0.1:8080/bazarr" + pingPath
	err = harness.Poll(ctx, startPeriod, healthEvery, func(ctx context.Context) error {
		status, _, herr := inHTTP(ctx, s.C, http.MethodGet, loopPing, nil, "")
		switch {
		case herr != nil:
			return harness.NotYet(herr)
		case status != http.StatusOK:
			return harness.NotYet(fmt.Errorf("status %d", status))
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("Bazarr never answered GET %s inside the container: %v", loopPing, err)
	}
	key, err := apiKey(ctx, s.C)
	if err != nil {
		tb.Fatal(err)
	}
	tb.hide(key)
	status, _, err := inHTTP(ctx, s.C, http.MethodGet, "http://127.0.0.1:6767/bazarr"+pingPath, nil, "")
	checks.True("nothing answers on 6767, the port config.yaml names", err != nil, fmt.Sprintf("status %d %s", status, errString(err)))
	code, out, err := probeHealth(ctx, s.C)
	checks.True("the shipped probe is unhealthy, naming the loopback address and what to change",
		err == nil && code == 1 && out == loopbackOnly, fmt.Sprintf("exit %d, printing %s %s", code, harness.Clip(out), errString(err)))
	resp, err := s.Get(ctx, "/bazarr"+pingPath, nil)
	checks.True("nothing outside the container reaches it", err != nil, fmt.Sprintf("status %d %s", resp.Status, errString(err)))

	status, body, err := inHTTP(ctx, s.C, http.MethodPost, "http://127.0.0.1:8080/bazarr/api/system/settings",
		map[string]string{"X-API-KEY": key, "Content-Type": "application/x-www-form-urlencoded"}, "settings-general-ip=%2A")
	if err != nil || status != http.StatusNoContent {
		tb.Fatalf("setting the address to * through Bazarr's settings: %d %s: %v", status, harness.Clip(body), err)
	}
	if err = s.Restart(ctx); err != nil {
		tb.Fatal(err)
	}
	if err = waitHealthy(ctx, s.C); err != nil {
		tb.Fatalf("Bazarr never became healthy after the address was set to *: %v", err)
	}
	resp, err = s.Get(ctx, "/bazarr"+pingPath, nil)
	harness.Answers(tb, "GET /bazarr"+pingPath+" from outside answers 200", http.StatusOK, resp, err)
	if err == nil {
		harness.Equal(checks, "it is Bazarr's ping", `{"status": "OK"}`, strings.TrimSpace(string(resp.Body)))
	}
	harness.StatusIs(tb, s, "GET "+pingPath+", outside the base URL, is no ping", http.StatusFound, pingPath)
}

// baseNoSlash is the one line the shipped probe prints for a base URL
// with no / at its start.
const baseNoSlash = `config: /config/config/config.yaml: general.base_url is "bazarr", and Bazarr stops at its start on ` +
	`a base URL that does not begin with /. Set it to /bazarr, and restart the container`

// TestBaseURLWithoutSlash is a config.yaml whose base URL is bazarr, with
// no / at its start. Bazarr hands it to Flask as the start of its routes,
// Flask refuses a route that does not begin with /, and Bazarr's launcher
// exits 150, its code for a child that ended unexpectedly, as does the
// container. The shipped probe, run on that /config, says so plainly,
// rather than ask for a ping at a URL Bazarr never serves.
func TestBaseURLWithoutSlash(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	vol := carryOver(t, e, image, "general:\n  ip: '*'\n  base_url: bazarr\n")
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), vol)
	spec.Network, spec.Extra = "none", engineLogs(e)
	c, err := e.Start(t.Context(), t, &spec)
	if err != nil {
		t.Fatal(err)
	}
	checks := harness.NewChecks(t)
	code, err := c.WaitExit(t.Context(), startPeriod)
	if err != nil {
		t.Fatal(err)
	}
	harness.Equal(checks, "the container exits 150, Bazarr's code for a child that ended unexpectedly", 150, code)
	harness.LogContains(t, c, "Flask refuses Bazarr's routes", "URL rule 'bazarr/api/swagger.json' must start with a slash.")
	res, err := e.Run(t.Context(), t, &harness.RunSpec{
		Image: image, Network: "none", Confine: harness.Contract(tmpfsSize), Mounts: []harness.Mount{vol},
		Entrypoint: []string{binary}, Args: []string{"health"},
	})
	if err != nil {
		t.Fatal(err)
	}
	harness.Equal(checks, "the shipped probe exits 1", 1, res.Code)
	harness.Equal(checks, "it says plainly what is wrong, and what to set", baseNoSlash, strings.TrimSpace(string(res.Stdout)+string(res.Stderr)))
}
