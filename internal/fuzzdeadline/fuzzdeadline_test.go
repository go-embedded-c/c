package fuzzdeadline

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeT struct{ msg string }

func (f *fakeT) Helper() {}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
}

func TestFastInputPasses(t *testing.T) {
	ft := &fakeT{}
	ran := false
	Run(ft, time.Second, "3 bytes", func() { ran = true })
	if ft.msg != "" || !ran {
		t.Fatalf("fast fn: msg %q, ran %v", ft.msg, ran)
	}
}

// TestHangFails is the seam: a fn that never returns must fail the exec, in
// about the bound, naming the input and the bound.
func TestHangFails(t *testing.T) {
	ft := &fakeT{}
	stop := make(chan struct{})
	defer close(stop)
	start := time.Now()
	Run(ft, 50*time.Millisecond, "7 bytes", func() { <-stop })
	if ft.msg == "" {
		t.Fatal("a hanging fn did not fail")
	}
	if !strings.Contains(ft.msg, "7 bytes") || !strings.Contains(ft.msg, "50ms") {
		t.Errorf("message %q lacks the input or the bound", ft.msg)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v for a 50ms bound", d)
	}
}
