// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package supervise is PID 1 around Bazarr's own launcher, bazarr.py,
// which it runs unchanged: it turns the engine's stop into the SIGINT
// Bazarr shuts down on, collects every process that ends in the
// container, and exits with the code the launcher's end means.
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
package supervise

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// StopBound is how long Bazarr has to end after the SIGINT before Run
// kills its process group: 1 s under the engine's default stop timeout of
// 10 s, since the engine's own SIGKILL would leave Run nothing to say.
// The launcher looks for the child's stop file every 5 s, so a stop takes
// up to 5 s on top of the child's own shutdown, which is well under a
// second, and stop-jobs.patch's wait for running jobs, 2 s at most:
// twenty idle stops spread across that cycle took from 0.2 s to 5.0 s.
const StopBound = 9 * time.Second

// stopBound is StopBound, which the tests shorten.
var stopBound = StopBound

// interruptCode is Bazarr's EXIT_INTERRUPT, -100, as an exit status: what
// its launcher exits with after a stop on SIGINT.
const interruptCode = 256 - 100

// killedCode is the exit status of a process ended by SIGKILL, as shells
// and engines write it: what Run returns when it had to kill Bazarr.
const killedCode = 128 + int(syscall.SIGKILL)

// Run starts argv, with env, in a process group of its own, so that a
// signal from a terminal reaches PID 1 alone, and returns once the
// process has ended. On the first SIGTERM or SIGINT this process gets,
// or once ctx ends, it sends SIGINT to that group, once. It collects the
// exit status of every child of this process meanwhile, the processes
// passed to it because their parent ended first among them.
//
// It returns 0 for a stop it began that ended cleanly: the launcher
// exited 0, or with Bazarr's interrupt code, 156, from the stop file its
// child wrote. Otherwise it returns the launcher's own code, as when
// Bazarr stops itself, crashes, or finds its port taken: Run never starts
// it again. If the group has not ended StopBound after the SIGINT, Run
// sends it SIGKILL, and returns 137 and an error saying so. What is left
// of the group once the launcher has ended is killed too. A start that
// fails returns 1 and the error.
func Run(ctx context.Context, argv, env []string) (exitCode int, err error) {
	if len(argv) == 0 {
		return 1, errors.New("supervise: no command")
	}
	// Before the start, so no stop that comes after it is missed
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	becomeSubreaper()

	p, status, err := launch(argv, env)
	if err != nil {
		return 1, err
	}
	defer func() { _ = p.Release() }()
	pgid := p.Pid

	done := ctx.Done()
	stopping := false
	timer := time.NewTimer(stopBound) // armed at the stop
	timer.Stop()
	defer timer.Stop()
	var bound <-chan time.Time
	for {
		select {
		case <-sigs:
		case <-done:
			done = nil
		case ws := <-status:
			// A process the launcher left behind would otherwise outlive
			// it, until PID 1's end takes the container down
			_ = syscall.Kill(-pgid, syscall.SIGKILL) // ESRCH: nothing was left
			return code(ws, stopping), nil
		case <-bound:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-status
			return killedCode, fmt.Errorf("bazarr did not stop within %s", stopBound)
		}
		if !stopping {
			stopping = true
			_ = syscall.Kill(-pgid, syscall.SIGINT) // ESRCH: it has just ended, which status says
			timer.Reset(stopBound)
			bound = timer.C
		}
	}
}

// code is Run's code for a launcher that ended with ws, in a stop Run
// began when stopping is true.
func code(ws syscall.WaitStatus, stopping bool) int {
	var c int
	switch {
	case ws.Exited():
		c = ws.ExitStatus()
	case ws.Signaled():
		c = 128 + int(ws.Signal())
	default:
		c = 1
	}
	if stopping && (c == 0 || c == interruptCode) {
		return 0
	}
	return c
}

// launch starts argv in a process group of its own, with /dev/null as its
// stdin, as Bazarr's launcher gives its child, and this process's stdout
// and stderr. The channel it returns receives the process's exit status.
func launch(argv, env []string) (*os.Process, <-chan syscall.WaitStatus, error) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = null.Close() }()
	reap.ensure()
	// Held from the start to the claim, so the reaper cannot hand on the
	// process's end before it is claimed
	reap.mu.Lock()
	defer reap.mu.Unlock()
	p, err := os.StartProcess(argv[0], argv, &os.ProcAttr{
		Env:   env,
		Files: []*os.File{null, os.Stdout, os.Stderr},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return nil, nil, err
	}
	status := make(chan syscall.WaitStatus, 1)
	reap.waiting[p.Pid] = status
	reap.wakeUp()
	return p, status, nil
}

// reap is the process's one reaper. A process can have only one: two
// goroutines calling Wait4(-1) would each collect the other's children.
var reap = &reaper{
	wake:    make(chan struct{}, 1),
	waiting: make(map[int]chan<- syscall.WaitStatus),
}

// reaper collects the exit status of every child of the process, with one
// goroutine calling Wait4(-1), and hands each to the Run that started it.
// The statuses of processes nobody here started, such as those passed to
// PID 1 when their parent ends first, are dropped once collected.
type reaper struct {
	once sync.Once
	wake chan struct{} // a child now exists, for Wait4 to wait for

	mu      sync.Mutex
	waiting map[int]chan<- syscall.WaitStatus // started, and not yet collected
}

// ensure starts r's goroutine, once.
func (r *reaper) ensure() {
	r.once.Do(func() { go r.run() })
}

func (r *reaper) run() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case err == nil:
			r.reaped(pid, ws)
		case errors.Is(err, syscall.EINTR):
		default:
			// ECHILD: no child exists until the next start
			<-r.wake
		}
	}
}

// reaped hands pid's status to the Run that started it, if one did.
func (r *reaper) reaped(pid int, ws syscall.WaitStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.waiting[pid]; ok {
		delete(r.waiting, pid)
		c <- ws
	}
}

// wakeUp tells r's goroutine that a child exists.
func (r *reaper) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
