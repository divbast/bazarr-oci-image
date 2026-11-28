// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package supervise

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The tests that send SIGTERM to this process run one at a time: every
// Run in the process would catch it.

// TestStopIsZero: a stop PID 1 was sent, which Bazarr ends as it does on
// SIGINT, by its stop file and its interrupt code, -100, seen as 156, is a
// clean stop, and Run returns 0.
func TestStopIsZero(t *testing.T) { //nolint:paralleltest // signals this process, which every Run in it would catch
	argv, env, dir := launcher(t, "stop")
	done := start(t, argv, env)
	waitReady(t, dir, done)
	stopPID1(t)
	r := finish(t, done)
	if r.code != 0 || r.err != nil {
		t.Errorf("Run() = %d, %v after SIGTERM, want 0, nil", r.code, r.err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bazarr.stop")); err != nil {
		t.Errorf("the launcher wrote no stop file, so it was never sent SIGINT: %v", err)
	}
}

// TestSIGINTGoesToGroup: the stop reaches every process in the launcher's
// group, as SIGINT, which Bazarr's child shuts down on. SIGTERM it would
// catch, close its database on, and keep running.
func TestSIGINTGoesToGroup(t *testing.T) { //nolint:paralleltest // signals this process, which every Run in it would catch
	argv, env, dir := launcher(t, "group")
	done := start(t, argv, env)
	waitReady(t, dir, done)
	stopPID1(t)
	r := finish(t, done)
	if r.code != 0 || r.err != nil {
		t.Errorf("Run() = %d, %v after SIGTERM, want 0, nil", r.code, r.err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "signal")) //nolint:gosec // G304: the test's own folder
	if err != nil {
		t.Fatalf("the process in the launcher's group got no signal: %v", err)
	}
	if want := syscall.SIGINT.String(); string(got) != want {
		t.Errorf("the process in the launcher's group got %q, want %q", got, want)
	}
}

// TestOwnExitPassesCode: a launcher that exits on its own, as Bazarr's
// does when a port is taken (-105, seen as 151), passes its code on.
func TestOwnExitPassesCode(t *testing.T) { //nolint:paralleltest // Run catches SIGTERM while it runs, which the other tests send
	argv, env, _ := launcher(t, "exit151")
	r := finish(t, start(t, argv, env))
	if r.code != 151 || r.err != nil {
		t.Errorf("Run() = %d, %v, want 151, nil", r.code, r.err)
	}
}

// TestStopBoundUnderEngineDefault: the bound is 9 s, which gives a stop
// all the time the engines' default stop timeout of 10 s allows, the
// launcher's 5 s poll of the stop file and stop-jobs.patch's 2 s wait for
// running jobs among it, and still leaves Run 1 s to kill the group and
// say so before the engine's own SIGKILL.
func TestStopBoundUnderEngineDefault(t *testing.T) {
	t.Parallel()
	const engineDefault = 10 * time.Second
	if StopBound != 9*time.Second || engineDefault-StopBound < time.Second {
		t.Errorf("StopBound = %v, want 9s, at least 1s under the engines' default %v", StopBound, engineDefault)
	}
}

// TestStopBound: a group that does not end within the bound after the
// SIGINT is killed whole, and Run says so, with 137.
func TestStopBound(t *testing.T) { //nolint:paralleltest // signals this process, and sets stopBound
	const bound = 300 * time.Millisecond
	stopBound = bound
	t.Cleanup(func() { stopBound = StopBound })

	argv, env, dir := launcher(t, "deaf")
	done := start(t, argv, env)
	leaf := waitReady(t, dir, done)
	pgid, err := syscall.Getpgid(leaf)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	stopPID1(t)
	r := finish(t, done)
	took := time.Since(at)
	if r.code != 137 {
		t.Errorf("Run() = %d, want 137", r.code)
	}
	if want := "bazarr did not stop within 300ms"; r.err == nil || r.err.Error() != want {
		t.Errorf("Run()'s error = %v, want %q", r.err, want)
	}
	if took < bound {
		t.Errorf("Run() returned %v after the SIGTERM, before the bound of %v", took, bound)
	}
	// Once killed, the group's last process is collected: then no process
	// is left in it, zombies included
	for end := time.Now().Add(waitFor); ; time.Sleep(5 * time.Millisecond) {
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("process group %d is still there", pgid)
		}
	}
}

// TestReapsOrphans: a process in the group whose parent ended first
// becomes PID 1's child, and once it ends, Run collects it, so no zombie
// is left.
func TestReapsOrphans(t *testing.T) { //nolint:paralleltest // signals this process, which every Run in it would catch
	needProc(t)
	argv, env, dir := launcher(t, "orphan")
	done := start(t, argv, env)
	orphan := waitReady(t, dir, done)
	if _, ppid, ok := procStat(t, orphan); !ok || ppid != os.Getpid() {
		t.Fatalf("the orphan %d has parent %d (exists: %v), want this process, %d", orphan, ppid, ok, os.Getpid())
	}
	if err := syscall.Kill(orphan, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(waitFor); ; time.Sleep(5 * time.Millisecond) {
		if _, _, ok := procStat(t, orphan); !ok {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the orphan %d ended and was never collected", orphan)
		}
	}
	if z := zombies(t); len(z) > 0 {
		t.Errorf("zombies left among this process's children: %v", z)
	}
	stopPID1(t)
	if r := finish(t, done); r.code != 0 || r.err != nil {
		t.Errorf("Run() = %d, %v after SIGTERM, want 0, nil", r.code, r.err)
	}
	if z := zombies(t); len(z) > 0 {
		t.Errorf("zombies left after Run returned: %v", z)
	}
}

// TestCode: how a launcher's end becomes Run's code.
func TestCode(t *testing.T) {
	t.Parallel()
	exited := func(code uint32) syscall.WaitStatus { return syscall.WaitStatus(code << 8) }
	for _, tt := range []struct {
		name     string
		ws       syscall.WaitStatus
		stopping bool
		want     int
	}{
		{"stop, interrupt code", exited(156), true, 0},
		{"stop, 0", exited(0), true, 0},
		{"stop, unexpected end", exited(150), true, 150},
		{"own exit, interrupt code", exited(156), false, 156},
		{"own exit, 0", exited(0), false, 0},
		{"own exit, port taken", exited(151), false, 151},
		{"killed", syscall.WaitStatus(syscall.SIGKILL), false, 137},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := code(tt.ws, tt.stopping); got != tt.want {
				t.Errorf("code(%#x, %v) = %d, want %d", uint32(tt.ws), tt.stopping, got, tt.want)
			}
		})
	}
}
