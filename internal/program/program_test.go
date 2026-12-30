// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package program

import (
	"testing"
	"time"
)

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
