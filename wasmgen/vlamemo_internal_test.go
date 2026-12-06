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
