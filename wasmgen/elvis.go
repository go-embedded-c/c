package wasmgen

import "github.com/go-embedded-c/c/internal/cc"

// pin is the value of the first operand of `x ?: y`, evaluated once.
type pin struct {
	local uint32 // a scalar: the local holding it
	s     scalar
	mem   bool  // a long double or __int128: 16 bytes at slot
	slot  int64 // in the frame
}

// pinned reports the pin of e, when e is the first operand of a `x ?: y`
// being compiled.
func (g *fgen) pinned(e cc.ExpressionNode) (pin, bool) {
	p, ok := g.pins[strip(e)]
	return p, ok
}

// elvis returns the node to compile as the middle operand of x, a ?:, and
// what to call when the conditional is done.
//
// With a middle operand it is x.ExpressionList. Without one, `x ?: y` is
// `x ? x : y` with x evaluated once (GCC manual, Conditionals): x is
// evaluated here, its value is kept in a local, or for a long double or an
// __int128 in a frame slot, and registered as the value of its own node; the
// controlling test and the middle operand both read it from there, through
// rvalue, ldAddr and iAddr, which look for it first. The type of the result
// is the one the front end gave `x ? x : y`.
//
// Nothing is left on the wasm stack, so the values the enclosing expression
// pushed stay below the `if` the caller opens.
func (g *fgen) elvis(x *cc.ConditionalExpression) (cc.ExpressionNode, func(), error) {
	if x.ExpressionList != nil {
		return x.ExpressionList, func() {}, nil
	}
	mid := x.LogicalOrExpression
	key := strip(mid)
	delete(g.pins, key) // a second pass over the same node evaluates it afresh
	t := mid.Type()
	var p pin
	switch {
	case isLD(t) || isI128(t):
		a, err := g.quadLocal(mid, t)
		if err != nil {
			return nil, nil, err
		}
		// A copy: an lvalue is read once, not once for the test and once for
		// the result (a volatile object is read once).
		p = pin{mem: true, slot: g.ldTemp()}
		g.slotAddress(p.slot)
		g.getLocal(a)
		g.constant(quadSize, intScalar)
		g.op(0xfc, 10, 0, 0) // memory.copy
	case isCx(t) || isLDCx(t) || isVec(t) || isAggregate(t):
		return nil, nil, unsupported(x, "?: without a middle operand on a "+typeName(t))
	default:
		from, err := g.rvalue(mid)
		if err != nil {
			return nil, nil, err
		}
		p = pin{local: g.local(from.vt), s: from}
		g.setLocal(p.local)
	}
	if g.pins == nil {
		g.pins = map[cc.ExpressionNode]pin{}
	}
	g.pins[key] = p
	return mid, func() { delete(g.pins, key) }, nil
}

// pinnedScalar pushes a pinned scalar.
func (g *fgen) pinnedScalar(p pin) scalar {
	g.getLocal(p.local)
	return p.s
}
