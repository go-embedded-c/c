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
	mu sync.Mutex
	m  map[weak.Pointer[T]]bool
}

func newVLACache[T any]() *vlaCache[T] {
	return &vlaCache[T]{m: map[weak.Pointer[T]]bool{}}
}

// memoVLA returns judge's answer for p, computed once per type object.
// judge runs outside the lock: it recurses into hasVLA.
func memoVLA[T any](c *vlaCache[T], p *T, judge func() bool) bool {
	k := weak.Make(p)
	if v, ok := c.load(k); ok {
		return v
	}
	v := judge()
	c.store(p, k, v)
	return v
}

func (c *vlaCache[T]) load(k weak.Pointer[T]) (v, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok = c.m[k]
	return v, ok
}

// store records v for p once; a cleanup drops the entry with p.
func (c *vlaCache[T]) store(p *T, k weak.Pointer[T], v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
