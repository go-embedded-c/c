package wasmgen

import (
	"runtime"
	"testing"
	"weak"
)

// TestMemoVLAJudgesOnce: memoVLA asks judge once per object, however many
// other objects are judged in between, and keeps each object's own answer.
func TestMemoVLAJudgesOnce(t *testing.T) {
	c := newVLACache[int]()
	a, b := new(int), new(int)
	judged := map[*int]int{}
	ask := func(p *int, v bool) bool {
		var got bool
		if err := noPanic(func() {
			got = memoVLA(c, p, func() bool { judged[p]++; return v })
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for range 3 {
		if !ask(a, true) {
			t.Error("a: got false, want the memoised true")
		}
		if ask(b, false) {
			t.Error("b: got true, want the memoised false")
		}
	}
	if judged[a] != 1 || judged[b] != 1 {
		t.Errorf("judged a %d times and b %d times, want once each", judged[a], judged[b])
	}
	runtime.KeepAlive(a)
	runtime.KeepAlive(b)
}

// TestMemoVLACycle: an object met again while it is judged is answered true
// without a second judgement, and that inner answer is not what is stored.
func TestMemoVLACycle(t *testing.T) {
	c := newVLACache[int]()
	p := new(int)
	judged, inner := 0, false
	var judge func() bool
	judge = func() bool {
		judged++
		if judged > 1 {
			t.Fatal("judged again inside its own judgement: no cycle guard")
		}
		inner = memoVLA(c, p, judge)
		return false
	}
	if memoVLA(c, p, judge) {
		t.Error("outer: got true, want its own judgement, false")
	}
	if !inner {
		t.Error("inner: got false, want true for a type in a cycle")
	}
	if v, ok := c.load(weak.Make(p)); !ok || v {
		t.Errorf("stored %v, %v; want false, true", v, ok)
	}
	runtime.KeepAlive(p)
}

// TestMemoVLAPanicAbandons: a judgement that panics leaves the object
// unjudged, so the next call judges it rather than meeting a stale cycle.
func TestMemoVLAPanicAbandons(t *testing.T) {
	c := newVLACache[int]()
	p := new(int)
	if err := noPanic(func() { memoVLA(c, p, func() bool { panic("judge") }) }); err == nil {
		t.Fatal("the judge's panic was swallowed")
	}
	var got bool
	if err := noPanic(func() { got = memoVLA(c, p, func() bool { return false }) }); err != nil {
		t.Fatal(err)
	}
	if got {
		t.Error("after a panic: got true, want a fresh judgement, false")
	}
	runtime.KeepAlive(p)
}

// TestVLACacheStoresOnce: a second store of a key already held, as when two
// compilations judge the same type at once, registers no second cleanup.
func TestVLACacheStoresOnce(t *testing.T) {
	c := newVLACache[[16]byte]()
	p := new([16]byte)
	k := weak.Make(p)
	c.store(p, k, true)
	if n := testing.AllocsPerRun(100, func() { c.store(p, k, false) }); n != 0 {
		t.Errorf("a second store allocated %v times, want 0: it registered another cleanup", n)
	}
	if v, ok := c.load(k); !ok || !v {
		t.Errorf("load = %v, %v; want the first answer, true, true", v, ok)
	}
	runtime.KeepAlive(p)
}
