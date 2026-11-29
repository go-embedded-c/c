// Package fuzzdeadline bounds one fuzz input. A fuzz target that hangs on an
// input leaves no crasher: the engine only saves an input whose exec
// FAILED, and a job killed by its runner fails nothing (CI run 46266021857,
// go-embedded-c/c, 46 minutes, no log, no testdata). Run turns the hang into
// a t.Fatalf, which the fuzz engine writes to testdata/fuzz/<Target>/.
package fuzzdeadline

import "time"

// Bound is the per-input deadline of the fuzz targets, far above the slowest
// seed (see the PR for the measurement) and far below a job's time limit.
const Bound = 5 * time.Second

// TB is the part of testing.TB that Run uses (a test can then pass a fake).
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Run calls fn in a goroutine and waits for it at most bound. If fn returns,
// Run returns; otherwise it fails t, naming what (the input length) and the
// bound.
//
// fn must not call t methods, and its results are read by the caller only
// after Run returns normally (the channel close orders them). After a
// timeout the goroutine is left running: Go cannot stop it. It shares no
// mutable state with a later exec as long as fn's callee does not (a
// cparse.Front only reads its config), and the failed exec ends the worker
// after minimisation, so the leak is bounded by the process.
func Run(t TB, bound time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("input (%s) still running after %v: a hang or a super-linear path", what, bound)
	}
}
