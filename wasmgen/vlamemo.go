package wasmgen

import (
	"runtime"
	"sync"
	"weak"

	"github.com/go-embedded-c/c/internal/cc"
)

// vlaMemo holds hasVLA's answer for each array, structure and union type
// it has judged. Without it the walk is exponential: an array bound may
// hold sizeof of the previous typedef twice, and a union may hold two
// members of the previous union, so a k-deep chain of either is walked 2^k
// times. The answer depends on the type object alone: the generator
// receives a translation unit the front end has finished typing, so no
// type object changes afterwards. The keys are weak: an entry leaves the
// memo with its type, so the memo holds no compilation alive.
var vlaMemo = struct {
	arrays  *vlaCache[cc.ArrayType]
	structs *vlaCache[cc.StructType]
	unions  *vlaCache[cc.UnionType]
}{newVLACache[cc.ArrayType](), newVLACache[cc.StructType](), newVLACache[cc.UnionType]()}

type vlaCache[T any] struct {
	mu      sync.Mutex
	m       map[weak.Pointer[T]]bool
	judging map[weak.Pointer[T]]struct{}
}

func newVLACache[T any]() *vlaCache[T] {
	return &vlaCache[T]{m: map[weak.Pointer[T]]bool{}, judging: map[weak.Pointer[T]]struct{}{}}
}

// memoVLA returns judge's answer for p, computed once per type object.
// judge runs outside the lock: it recurses into hasVLA.
//
// A type met again while it is being judged is in a cycle: an array bound
// inside a structure that takes sizeof of that structure, which cc/v4
// accepts and clang refuses (sizeof of an incomplete type). Such a type is
// answered variable length, so the generator refuses it; true propagates up
// every edge of the walk, so each type on the cycle gets that answer
// whichever one is judged first. The judging set is shared by every
// goroutine: it assumes, as cc/v4's own lazily completed types do, that one
// AST is compiled by one goroutine at a time.
func memoVLA[T any](c *vlaCache[T], p *T, judge func() bool) bool {
	k := weak.Make(p)
	if v, ok := c.begin(k); ok {
		return v
	}
	stored := false
	defer func() {
		if !stored { // judge panicked: the type is no longer being judged
			c.abandon(k)
		}
	}()
	v := judge()
	c.store(p, k, v)
	stored = true
	return v
}

// begin returns the answer known for k, true for a type being judged, or
// marks k as being judged and reports that no answer is known.
func (c *vlaCache[T]) begin(k weak.Pointer[T]) (v, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok = c.m[k]; ok {
		return v, true
	}
	if _, ok = c.judging[k]; ok {
		return true, true
	}
	c.judging[k] = struct{}{}
	return false, false
}

func (c *vlaCache[T]) abandon(k weak.Pointer[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.judging, k)
}

func (c *vlaCache[T]) load(k weak.Pointer[T]) (v, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok = c.m[k]
	return v, ok
}

// store records v for p once and ends its judgement; a cleanup drops the
// entry with p.
func (c *vlaCache[T]) store(p *T, k weak.Pointer[T], v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.judging, k)
	if _, ok := c.m[k]; ok {
		return
	}
	c.m[k] = v
	runtime.AddCleanup(p, func(k weak.Pointer[T]) {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.m, k)
	}, k)
}
