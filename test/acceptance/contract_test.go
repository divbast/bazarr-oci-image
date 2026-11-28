// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/divbast/ci/contract"
	"github.com/divbast/ci/harness"
)

// What the image's contract says of every container here.
const (
	// tmpfsSize is the size of /tmp the image is run with. Bazarr's
	// temporary files go to /config/tmp, which TMPDIR names, so /tmp
	// holds nothing of Bazarr's. Every container gets exactly this, so no
	// check passes on more room than the contract grants.
	tmpfsSize = "16m"
	// appPort serves Bazarr's web UI and API, and its ping with them.
	appPort = 8080
	// startPeriod is the image's HEALTHCHECK start period: how long a
	// start may take before a failed check counts, and how long the suite
	// waits for one. A start where GitHub and jsDelivr never answer took
	// 158.5 s, as Bazarr waits out its release and announcement checks
	// before its web server starts.
	startPeriod = 180 * time.Second
)

// binary is the image's command: PID 1, the health check, and the
// contract's Exec.
const binary = "/usr/local/bin/divbast-bazarr"

// serverArgv is PID 1's argv: the image's command, which stays PID 1 and
// runs Bazarr's launcher under it.
var serverArgv = []string{binary, "serve"}

// healthCmd is the shipped health probe, as the image's HEALTHCHECK runs
// it and a Podman user passes it with --health-cmd.
var healthCmd = []string{binary, "health"}

// pingPath is Bazarr's ping, which needs no API key: what the health
// probe asks for, after the base URL, none by default.
const pingPath = "/api/system/ping"

// TestContract runs divbast's confinement contract against the image, on a
// network with no route out: no capability, no new privileges, a seccomp
// filter, a read-only root and no writable mount that can execute but
// /config, uid 65532, PID 1 the image's command, no shell and no package
// manager, 8080 the one TCP port and no UDP, no egress, and the
// HEALTHCHECK. It starts on an empty /config volume, so Bazarr's first
// start runs under the contract too, and its checks begin once the
// shipped probe passes. The API key Bazarr then makes is hidden from
// everything the contract prints.
func TestContract(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	contract.Run(t, &contract.Config{
		Image:      image,
		AppPort:    appPort,
		HealthPort: 0,
		HealthPath: pingPath,
		TmpfsSize:  tmpfsSize,
		PID1:       serverArgv,
		Exec:       []string{binary, "version"},
		HealthCmd:  healthCmd,
		Redact:     tb.redact,
		Healthcheck: contract.Healthcheck{
			Test:        slices.Concat([]string{"CMD"}, healthCmd),
			Interval:    30 * time.Second,
			Timeout:     10 * time.Second,
			StartPeriod: startPeriod,
			Retries:     3,
		},
		Mounts: func(tb testing.TB) []harness.Mount {
			tb.Helper()
			return []harness.Mount{configVolume(tb, e)}
		},
		Ready: func(ctx context.Context, c *harness.Container) error {
			if err := waitHealthy(ctx, c); err != nil {
				return err
			}
			key, err := apiKey(ctx, c)
			if err != nil {
				return fmt.Errorf("reading the API key: %w", err)
			}
			tb.hide(key)
			return nil
		},
	})
}
