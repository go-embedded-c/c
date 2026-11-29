package wasmgen

import (
	"sort"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/wasm"
)

// Structuring follows N. Ramsey, "Beyond Relooper: Recursive Translation
// of Unstructured Control Flow to Structured Control Flow", PACMPL 6 ICFP
// (2022), section 5: doTree, nodeWithin and doBranch recurse over the
// dominator tree, with children ordered by reverse postorder (RPO). A node
// with two or more forward in-edges is a merge node and is placed after a
// block that its predecessors exit; a node with a back in-edge is a loop
// header and is wrapped in a loop. It needs a reducible graph: C without
// goto always gives one (W7 adds goto and node splitting).

// Opcodes of control (wasm 3.0, 5.3-binary.instructions.spectec).
const (
	opBlock = 0x02
	opLoop  = 0x03
	opIf    = 0x04
	opElse  = 0x05
	opEnd   = 0x0b
	opBr    = 0x0c
	voidBT  = 0x40 // the empty block type
)

type frameKind int

const (
	frameIf frameKind = iota
	frameLoop
	frameBlock
)

// frame is a syntactic form enclosing the code being emitted; a loop is
// labelled by its header, a block by the node that follows it.
type frame struct {
	kind  frameKind
	label *block
}

// out is the structured function body being assembled.
type out struct {
	code   []byte
	relocs []wasm.Reloc
	calls  []callSite
}

type structurer struct {
	g     *fgen
	n     cc.Node
	out   out
	merge map[*block]bool
	loop  map[*block]bool
	err   error
}

// structure numbers the reachable blocks, builds the dominator tree and
// emits the structured body. With exit nil the blocks are a function body,
// every path of which returns. Otherwise they are a region (a statement
// expression, stmtexpr.go) whose paths end in a jump to exit, a block
// outside the graph: the region is wrapped in a wasm block labelled by exit,
// and such a jump is a br out of it, so that nothing the structurer places
// after the last node runs by falling through. (Without goto, which a
// statement expression may not hold here, no body has been found where the
// structurer places anything after its end; the br does not rely on that.)
func (g *fgen) structure(n cc.Node, exit *block) (out, []callSite, error) {
	// An irreducible graph is made reducible by dispatch blocks
	// (irreducible.go), one per multiple-entry loop; each fix is followed by
	// a new analysis. The fixes add no copy of any code, and are bounded.
	limit := 2*len(g.blocks) + 64
	var order []*block
	for fixes := 0; ; fixes++ {
		var p, b *block
		order, p, b = g.analyze(exit)
		if p == nil {
			break
		}
		if fixes == maxIrreducibleFixes || len(g.blocks) > limit || !g.fixIrreducible(order, exit, b) {
			return out{}, nil, unsupported(n, "irreducible control flow beyond the limit")
		}
	}
	entry := order[0]
	s := &structurer{g: g, n: n, merge: map[*block]bool{}, loop: map[*block]bool{}}
	for _, b := range order {
		if b != entry {
			b.idom.kids = append(b.idom.kids, b)
		}
		forward := 0
		for _, p := range b.preds {
			if p.rpo < b.rpo {
				forward++
				continue
			}
			s.loop[b] = true // a back edge, which analyze checked
		}
		s.merge[b] = forward >= 2
	}
	return g.emitStructured(s, entry, exit)
}

// analyze numbers the reachable blocks in reverse postorder, records their
// predecessors and immediate dominators, and returns them in that order. It
// also returns the first edge p -> b that goes back (p after b in the order)
// although b does not dominate p, which makes the graph irreducible; nil if
// none.
func (g *fgen) analyze(exit *block) (order []*block, badP, badB *block) {
	entry := g.blocks[0]
	for _, b := range g.blocks {
		b.rpo, b.preds, b.idom, b.kids = -1, nil, nil, nil
	}
	if exit != nil {
		exit.rpo = -1
	}
	// Postorder by an explicit DFS: a hostile function cannot exhaust the
	// goroutine stack through recursion here.
	var post []*block
	visited := map[*block]bool{entry: true}
	type item struct {
		b    *block
		next int
	}
	stack := []item{{b: entry}}
	for len(stack) != 0 {
		top := &stack[len(stack)-1]
		if top.next < len(top.b.succ) {
			s := top.b.succ[top.next]
			top.next++
			if s != exit && !visited[s] {
				visited[s] = true
				stack = append(stack, item{b: s})
			}
			continue
		}
		post = append(post, top.b)
		stack = stack[:len(stack)-1]
	}
	order = make([]*block, len(post))
	for i, b := range post {
		b.rpo = len(post) - 1 - i
		order[b.rpo] = b
	}
	for _, b := range order {
		for _, s := range b.succ {
			if s != exit {
				s.preds = append(s.preds, b)
			}
		}
	}

	// Dominators: K. Cooper, T. Harvey, K. Kennedy, "A Simple, Fast
	// Dominance Algorithm" (2001), iterating over RPO.
	entry.idom = entry
	intersect := func(a, b *block) *block {
		for a != b {
			for a.rpo > b.rpo {
				a = a.idom
			}
			for b.rpo > a.rpo {
				b = b.idom
			}
		}
		return a
	}
	for changed := true; changed; {
		changed = false
		for _, b := range order[1:] {
			var nd *block
			for _, p := range b.preds {
				if p.idom == nil {
					continue
				}
				if nd == nil {
					nd = p
				} else {
					nd = intersect(p, nd)
				}
			}
			if nd != b.idom {
				b.idom, changed = nd, true
			}
		}
	}
	dominates := func(a, b *block) bool {
		for {
			if a == b {
				return true
			}
			if b == entry {
				return false
			}
			b = b.idom
		}
	}

	for _, b := range order {
		for _, p := range b.preds {
			// A back edge p -> b: reducible iff b dominates p.
			if p.rpo >= b.rpo && !dominates(b, p) {
				return order, p, b
			}
		}
	}
	return order, nil, nil
}

// emitStructured emits the analysed graph from entry, wrapped for a region
// with an exit (see structure).
func (g *fgen) emitStructured(s *structurer, entry, exit *block) (out, []callSite, error) {
	if exit != nil {
		s.emit(opBlock, voidBT)
		s.doTree(entry, []frame{{frameBlock, exit}})
		s.emit(opEnd)
		if s.err != nil {
			return out{}, nil, s.err
		}
		return s.out, s.out.calls, nil
	}
	s.doTree(entry, nil)
	if s.err != nil {
		return out{}, nil, s.err
	}
	if !g.void {
		// Every path returned; the end of the body is unreachable, and
		// unreachable makes the missing result valid.
		s.emit(opUnreachable)
	}
	return s.out, s.out.calls, nil
}

func (s *structurer) emit(b ...byte) { s.out.code = append(s.out.code, b...) }

func push(ctx []frame, f frame) []frame {
	// The contexts nest strictly: a pushed context is dead when its call
	// returns, so the siblings may share the backing array. Copying here
	// made a switch of n cases cost O(n^2) memory.
	return append(ctx, f)
}

// doTree emits x and the nodes it dominates (Ramsey, lines 1-7).
func (s *structurer) doTree(x *block, ctx []frame) {
	var ys []*block
	for _, k := range x.kids {
		if s.merge[k] {
			ys = append(ys, k)
		}
	}
	sort.Slice(ys, func(i, j int) bool { return ys[i].rpo > ys[j].rpo })
	if s.loop[x] {
		s.emit(opLoop, voidBT)
		s.nodeWithin(x, ys, push(ctx, frame{frameLoop, x}))
		s.emit(opEnd)
		return
	}
	s.nodeWithin(x, ys, ctx)
}

// nodeWithin places x inside one block per merge child, the child with the
// highest RPO outermost (lines 8-21).
func (s *structurer) nodeWithin(x *block, ys []*block, ctx []frame) {
	if len(ys) != 0 {
		y := ys[0]
		s.emit(opBlock, voidBT)
		s.nodeWithin(x, ys[1:], push(ctx, frame{frameBlock, y}))
		s.emit(opEnd)
		s.doTree(y, ctx)
		return
	}
	s.actions(x)
	switch x.term {
	case termJump:
		s.doBranch(x, x.succ[0], ctx)
	case termCond:
		s.emit(opIf, voidBT)
		inner := push(ctx, frame{kind: frameIf})
		s.doBranch(x, x.succ[0], inner)
		s.emit(opElse)
		s.doBranch(x, x.succ[1], inner)
		s.emit(opEnd)
	}
}

// doBranch emits the transfer from x to y: a br to an enclosing loop or
// block, or y itself when x is its only forward predecessor (lines 22-26).
func (s *structurer) doBranch(x, y *block, ctx []frame) {
	if y.rpo <= x.rpo || s.merge[y] {
		for i := len(ctx) - 1; i >= 0; i-- {
			if f := ctx[i]; f.kind != frameIf && f.label == y {
				s.emit(opBr)
				s.out.code = wasm.AppendULEB(s.out.code, uint64(len(ctx)-1-i))
				return
			}
		}
		if s.err == nil {
			s.err = unsupported(s.n, "control flow the structurer could not place")
		}
		return
	}
	s.doTree(y, ctx)
}

// actions appends x's code, moving its relocations and call sites.
func (s *structurer) actions(x *block) {
	base := uint32(len(s.out.code))
	s.out.code = append(s.out.code, x.code...)
	for _, r := range x.relocs {
		r.Offset += base
		s.out.relocs = append(s.out.relocs, r)
	}
	for _, c := range x.calls {
		c.offset += base
		s.out.calls = append(s.out.calls, c)
	}
}
