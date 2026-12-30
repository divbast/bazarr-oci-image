// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package program is how PID 1 runs Bazarr's own launcher, bazarr.py,
// which it runs unchanged, and stops it, with divbast/ci's package
// supervise: it turns the engine's stop into the SIGINT Bazarr shuts down
// on, and exits with the code the launcher's end means.
//
// Bazarr's launcher starts its child, bazarr/main.py, and starts it again
// when the child asks for a restart, through its restart file. Neither
// handles SIGTERM as a stop: the launcher has no handler for it, so as
// PID 1 the kernel would drop it, and the child catches it, closes its
// database and keeps running. SIGINT is their stop. The child closes its
// database and its web server, writes its exit code, Bazarr's interrupt
// code, to its stop file and exits; the launcher, which takes the SIGINT
// it gets itself as no more than a note, finds the stop file, and exits
// with that code. So Run sends one SIGINT to the launcher's whole process
// group, the child in it, and to nothing else.
package program

import (
	"context"
	"syscall"
	"time"

	"github.com/divbast/ci/supervise"
)

// StopBound is how long Bazarr has to end after the SIGINT before Run
// kills its process group: 1 s under the engine's default stop timeout of
// 10 s.
// The launcher looks for the child's stop file every 5 s, so a stop takes
// up to 5 s on top of the child's own shutdown, which is well under a
// second, and stop-jobs.patch's wait for running jobs, 2 s at most:
// twenty idle stops spread across that cycle took from 0.2 s to 5.0 s.
const StopBound = 9 * time.Second

// interruptCode is Bazarr's EXIT_INTERRUPT, -100, as an exit status: what
// its launcher exits with after a stop on SIGINT.
const interruptCode = 256 - 100

// Run runs argv, Bazarr's launcher, with env until it ends, as
// supervise.Run does. A stop it began that the launcher ends with 0 or
// with Bazarr's interrupt code returns 0; past StopBound it kills the
// launcher's process group. Once the launcher has ended it kills what is
// left of the group too: a process left behind would otherwise outlive the
// launcher, until PID 1's end takes the container down.
func Run(ctx context.Context, argv, env []string) (int, error) {
	return supervise.Run(ctx, &supervise.Program{
		Name:       "bazarr",
		Argv:       argv,
		Env:        env,
		StopSignal: syscall.SIGINT,
		StopGroup:  true,
		KillGroup:  true,
		SweepGroup: true,
		StopBound:  StopBound,
		StopCodes:  []int{0, interruptCode},
	})
}
