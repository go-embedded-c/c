package wasmgen

import (
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/wasm"
)

// Memory (W4a): pointers, arrays, objects whose address is taken, string
// literals, and the static initialisers that hold addresses.
//
// A local whose address is taken, or an array, lives in the function's
// frame on the linear stack (BasicCABI.md): the prologue moves
// __stack_pointer down by the frame size, keeping its old value in a local
// (top) and the new one in another (fp); every return restores top. An
// object's address is fp plus its offset.

// staticInit writes the initialisers ins of a static object into seg, in
// order: constants as bytes, addresses as R_WASM_MEMORY_ADDR_I32 and
// R_WASM_TABLE_INDEX_I32 relocations. cc/v4 gives every leaf its offset
// from the start of the object.
func (m *module) staticInit(seg *wasm.Segment, ins ...*cc.Initializer) error {
	w := &segInit{seg: seg, relocs: make(map[uint32]wasm.Reloc, len(seg.Relocs))}
	for _, r := range seg.Relocs {
		w.relocs[r.Offset] = r
	}
	var err error
	for _, in := range ins {
		if err = m.staticLeaves(in, w); err != nil {
			break
		}
	}
	// In offset order, as wasm-ld requires ("relocations not in offset
	// order").
	seg.Relocs = seg.Relocs[:0]
	for _, off := range slices.Sorted(maps.Keys(w.relocs)) {
		seg.Relocs = append(seg.Relocs, w.relocs[off])
	}
	return err
}

// initializers returns the initialisers of a braced list, in order.
func initializers(l *cc.InitializerList) []*cc.Initializer {
	var ins []*cc.Initializer
	for ; l != nil; l = l.InitializerList {
		ins = append(ins, l.Initializer)
	}
	return ins
}

// segInit is a segment being initialised and its relocations by offset.
// A later designator for the same subobject overrides the earlier one
// (C11 6.7.9p19), an address as well as a number: every leaf removes the
// relocations its bytes overlap before it writes, so at most one is left
// per address slot and none under a number ({[0] = &x, [0] = 0} kept the
// relocation of &x, and two of [0 ... 3] = &x two per slot, which wasm-ld
// refuses).
type segInit struct {
	seg    *wasm.Segment
	relocs map[uint32]wasm.Reloc
}

// relocBytes bounds the encoding of one data relocation: its type byte
// and three LEB128 of at most 5 bytes. MaxModuleBytes counts it, since
// "int *p[N] = {[0 ... N-1] = &x}" is a relocation per element; repeated,
// 1 MiB of object had 78 MB of them.
const relocBytes = 16

// unreloc removes the relocations whose 4-byte slot overlaps [off,
// off+size), walking the shorter of the range and the map: the work is at
// most that of writing the bytes.
func (m *module) unreloc(w *segInit, off, size int64) {
	lo, hi := max(off-3, 0), off+size // the slots that start in [lo, hi)
	if hi-lo <= int64(len(w.relocs)) {
		for at := lo; at < hi; at++ {
			if _, ok := w.relocs[uint32(at)]; ok {
				delete(w.relocs, uint32(at))
				m.used -= relocBytes
			}
		}
		return
	}
	for at := range w.relocs {
		if int64(at) >= lo && int64(at) < hi {
			delete(w.relocs, at)
			m.used -= relocBytes
		}
	}
}

// reloc stores r for the 4-byte address at r.Offset, counted in the
// object, after unreloc has removed what the slot overlapped.
func (m *module) reloc(n cc.Node, w *segInit, r wasm.Reloc) error {
	if err := m.room(n, relocBytes); err != nil {
		return err
	}
	clear(w.seg.Init[r.Offset : r.Offset+4])
	w.relocs[r.Offset] = r
	m.used += relocBytes
	return nil
}

// staticLeaves writes the leaves of in through w.
func (m *module) staticLeaves(in *cc.Initializer, w *segInit) error {
	seg := w.seg
	if in.AssignmentExpression == nil {
		for l := in.InitializerList; l != nil; l = l.InitializerList {
			if err := m.staticLeaves(l.Initializer, w); err != nil {
				return err
			}
		}
		return nil
	}
	if bitfieldLeaf(in) {
		u, err := unitOf(in, in.Field())
		if err != nil {
			return err
		}
		v, ok := intValue(in.AssignmentExpression)
		if !ok {
			return unsupported(in, "non-constant bit-field initializer")
		}
		off := in.Offset()
		if off < 0 || off > int64(len(seg.Init))-u.bytes {
			return unsupported(in, "initializer outside its object")
		}
		m.unreloc(w, off, u.bytes)
		staticBitfield(seg.Init, off, u, v)
		return nil
	}
	t, e, off := in.Type(), in.AssignmentExpression, in.Offset()
	for i := range in.Len() {
		at := off + i*t.Size()
		// Written without a sum that could wrap: the leaf is inside the
		// storage computed for the object, a flexible array member's tail
		// included, or it is refused.
		if at < 0 || at > int64(len(seg.Init))-t.Size() {
			return unsupported(in, "initializer outside its object")
		}
		if err := m.staticValue(e, t, w, at); err != nil {
			return err
		}
	}
	return nil
}

// stripPointerCasts removes the casts to pointer types around e, as in
// (void *)f.
func stripPointerCasts(e cc.ExpressionNode) cc.ExpressionNode {
	for {
		e = strip(e)
		c, ok := e.(*cc.CastExpression)
		if !ok || c.Case != cc.CastExpressionCast || c.Type().Kind() != cc.Ptr {
			return e
		}
		e = c.CastExpression
	}
}

// bitfieldLeaf reports whether the initializer leaf in initializes a
// bit-field: its bits share bytes with its neighbours, so a store of its
// type would overwrite them (gcc torture 20230630-1.c).
func bitfieldLeaf(in *cc.Initializer) bool {
	f := in.Field()
	return f != nil && f.IsBitfield()
}

// staticValue writes the value of e, of type t, at off in w, over what an
// earlier initialiser wrote there.
func (m *module) staticValue(e cc.ExpressionNode, t cc.Type, w *segInit, off int64) error {
	seg := w.seg
	m.unreloc(w, off, t.Size())
	if a, ok := t.(*cc.ArrayType); ok {
		// wchar_t s[N] = L"…": the literal's elements, then zeros.
		if b, ok := wideBytes(e); ok {
			copy(seg.Init[off:off+t.Size()], b)
			return nil
		}
		// char s[N] = "…": the literal's bytes, then zeros.
		v, ok := stringValue(e)
		if !ok || a.Elem().Size() != 1 {
			return unsupported(e, "array initializer")
		}
		copy(seg.Init[off:off+t.Size()], v)
		return nil
	}
	if isI128(t) {
		// The 16 bytes of a constant, computed in math/big (int128.go).
		if !i128Static(e, t, seg.Init[off:off+quadSize]) {
			return unsupported(e, "non-constant initializer")
		}
		return nil
	}
	if isLD(t) {
		// The 16 bytes of the binary128 value, computed exactly (quad.go).
		if !ldStatic(e, seg.Init[off:]) {
			return unsupported(e, "non-constant initializer")
		}
		return nil
	}
	if isLDCx(t) {
		// A real constant, computed exactly as quad.go does, and a +0
		// imaginary part (the segment is zeroed). A complex constant would
		// need the parts in 113 bits, which cxConst does not keep: refused.
		if isCx(e.Type()) || isLDCx(e.Type()) || !ldStatic(e, seg.Init[off:]) {
			return unsupported(e, "non-constant initializer")
		}
		return nil
	}
	if isCx(t) {
		// The two parts of a constant, real then imaginary (cx.go); a real
		// constant has an imaginary part of +0.
		v, ok := cxConst(e)
		if !ok {
			f, okf := floatConst(e)
			if !okf {
				return unsupported(e, "non-constant initializer")
			}
			v = complex(f, 0)
		}
		el := cxElem(t)
		for i, part := range []float64{real(v), imag(v)} {
			var b []byte
			switch {
			case el.vt == wasm.F32:
				b = binary.LittleEndian.AppendUint32(nil, math.Float32bits(float32(part)))
			case el.vt == wasm.F64:
				b = binary.LittleEndian.AppendUint64(nil, math.Float64bits(part))
			case el.vt == wasm.I64:
				b = binary.LittleEndian.AppendUint64(nil, uint64(int64(part)))
			default:
				// An i32 part of 8, 16 or 32 bits: its low bytes.
				b = binary.LittleEndian.AppendUint32(nil, uint32(int64(part)))[:el.bits/8]
			}
			copy(seg.Init[off+int64(i*len(b)):], b)
		}
		return nil
	}
	if isVec(t) {
		// A vector leaf (an element of an array of vectors, a member): a
		// compound literal of the same type, whose braced list is evaluated
		// as its own object (the unlisted elements stay zero), then copied. An
		// address in it is refused, as clang does ("not a compile-time
		// constant"): copying the bytes alone wrote 0 for {(v4){(int)&x, 1}}.
		x, ok := strip(e).(*cc.PostfixExpression)
		if !ok || x.Case != cc.PostfixExpressionComplit || !isVec(x.Type()) || x.Type().Size() != t.Size() {
			return unsupported(e, "non-constant initializer")
		}
		tmp := wasm.Segment{Init: make([]byte, t.Size())}
		if err := m.staticInit(&tmp, initializers(x.InitializerList)...); err != nil {
			return err
		}
		if len(tmp.Relocs) != 0 {
			return unsupported(e, "non-constant initializer")
		}
		copy(seg.Init[off:off+t.Size()], tmp.Init)
		return nil
	}
	s, ok := scalarOf(t)
	if !ok {
		return unsupported(e, "initializer of type "+typeName(t))
	}
	if s.isFloat {
		bits, ok := staticFloatBits(e, s)
		if !ok {
			return unsupported(e, "non-constant initializer")
		}
		b := binary.LittleEndian.AppendUint64(nil, bits)
		copy(seg.Init[off:], b[:s.bits/8])
		return nil
	}
	if s.ptr {
		if d := addressedFunction(stripPointerCasts(e)); d != nil {
			// int (*p)(void) = f: the function's table index.
			sym, err := m.staticFunc(e, d)
			if err != nil {
				return err
			}
			return m.reloc(e, w, wasm.Reloc{Type: wasm.RelocTableIndexI32, Offset: uint32(off), Symbol: sym})
		}
	}
	if v, ok := m.labelConst(e); ok {
		// &&label, or the difference of two: a number (labeladdr.go).
		b := binary.LittleEndian.AppendUint64(nil, uint64(convertConst(v, s)))
		copy(seg.Init[off:], b[:s.bits/8])
		return nil
	}
	if v, ok := intValue(e); ok {
		b := binary.LittleEndian.AppendUint64(nil, uint64(convertConst(v, s)))
		copy(seg.Init[off:], b[:s.bits/8])
		return nil
	}
	if fs, ok := floatScalarOf(e.Type()); ok || isLD(e.Type()) {
		// int i = 2.5: toward zero (C11 6.3.1.4p1); out of range is
		// undefined, and refused.
		v, ok := floatConst(e)
		if (fs.isFloat || isLD(e.Type())) && ok && v > -(1<<63) && v < 1<<63 {
			b := binary.LittleEndian.AppendUint64(nil, uint64(convertConst(int64(v), s)))
			copy(seg.Init[off:], b[:s.bits/8])
			return nil
		}
		return unsupported(e, "non-constant initializer")
	}
	if s.bits != 32 {
		return unsupported(e, "non-constant initializer")
	}
	sym, addend, err := m.staticAddr(e)
	if err != nil {
		return err
	}
	return m.reloc(e, w, wasm.Reloc{Type: wasm.RelocMemoryAddrI32, Offset: uint32(off), Symbol: sym, Addend: int32(addend)})
}

// stringValue returns the bytes of a string literal expression.
func stringValue(e cc.ExpressionNode) (string, bool) {
	e = strip(e)
	if p, ok := e.(*cc.PrimaryExpression); ok && p.Case == cc.PrimaryExpressionString {
		if v, ok := p.Value().(cc.StringValue); ok {
			return string(v), true
		}
	}
	return "", false
}

// wideBytes returns the elements of the wide string literal e, its
// terminating null included, as little-endian bytes, when its elements are
// width bytes wide (C11 6.7.9p15: an array whose element type is compatible
// with wchar_t is initialised from L"…"). wasm32's wchar_t is a 32-bit int.
//
// The front end gives a wide literal the value of the target's wchar_t, and
// checks that the array's elements have its size, so no width is tested here.
func wideBytes(e cc.ExpressionNode) ([]byte, bool) {
	v, ok := strip(e).Value().(cc.UTF32StringValue)
	if !ok {
		return nil, false
	}
	b := make([]byte, 0, 4*len(v))
	for _, r := range v {
		b = binary.LittleEndian.AppendUint32(b, uint32(r))
	}
	return b, true
}

// literalSize is the size of a string literal's array: its bytes and the
// terminating NUL. cc/v4 types the literal already decayed to a pointer,
// so the type does not give it.
func literalSize(v cc.StringValue) int64 {
	if strings.HasSuffix(string(v), "\x00") {
		return int64(len(v))
	}
	return int64(len(v)) + 1
}

// strip removes parentheses and single-element comma lists.
func strip(e cc.ExpressionNode) cc.ExpressionNode {
	for {
		switch x := e.(type) {
		case *cc.PrimaryExpression:
			if x.Case == cc.PrimaryExpressionExpr {
				e = x.ExpressionList
				continue
			}
		case *cc.ExpressionList:
			if x.ExpressionList == nil {
				e = x.AssignmentExpression
				continue
			}
		case *cc.PostfixExpression:
			if x.Case == cc.PostfixExpressionPrimary {
				e = x.PrimaryExpression
				continue
			}
			if c := chosen(x); c != cc.ExpressionNode(x) {
				// __builtin_choose_expr is its value operand.
				e = c
				continue
			}
		case *cc.CastExpression:
			if x.Case == cc.CastExpressionUnary {
				e = x.UnaryExpression
				continue
			}
		case *cc.UnaryExpression:
			if x.Case == cc.UnaryExpressionPostfix {
				e = x.PostfixExpression
				continue
			}
		}
		return e
	}
}

// staticAddr evaluates an address constant (C11 6.6p9): the address of a
// static object, an array that decays, or a string literal, plus or minus
// an integer constant. It returns the data symbol and the byte addend.
func (m *module) staticAddr(e cc.ExpressionNode) (uint32, int64, error) {
	e = strip(e)
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		switch x.Case {
		case cc.PrimaryExpressionString:
			v, ok := x.Value().(cc.StringValue)
			if !ok {
				return 0, 0, unsupported(x, "wide string literal")
			}
			return m.stringLiteral(string(v), literalSize(v)), 0, nil
		case cc.PrimaryExpressionIdent:
			d, ok := x.ResolvedTo().(*cc.Declarator)
			if ok && (d.Type().Kind() == cc.Array || d.Type().Kind() == cc.Function) && d.StorageDuration() == cc.Static && !d.IsParam() {
				return m.staticObject(x, d)
			}
		}
	case *cc.PostfixExpression:
		// a[1] of char a[2][5], (int[2]){1, 2}, s.arr, p->arr: an array,
		// converted to its address.
		switch x.Case {
		case cc.PostfixExpressionIndex, cc.PostfixExpressionComplit, cc.PostfixExpressionSelect, cc.PostfixExpressionPSelect:
			if designatesArray(x) {
				return m.staticLvalue(x)
			}
		}
	case *cc.CastExpression:
		if s, ok := scalarOf(x.Type()); ok && s.bits == 32 {
			return m.staticAddr(x.CastExpression)
		}
	case *cc.UnaryExpression:
		if x.Case == cc.UnaryExpressionAddrof {
			return m.staticLvalue(x.CastExpression)
		}
	case *cc.AdditiveExpression:
		if s, ok := scalarOf(x.Type()); ok && s.ptr {
			a, b := x.AdditiveExpression, x.MultiplicativeExpression
			if _, ok := scalarOf(a.Type()); !ok || !isPtrOrArray(a.Type()) {
				a, b = b, a
			}
			k, ok := intValue(b)
			if !ok {
				break
			}
			if x.Case == cc.AdditiveExpressionSub {
				k = -k
			}
			sym, addend, err := m.staticAddr(a)
			return sym, addend + k*s.elem, err
		}
	}
	return 0, 0, unsupported(e, "non-constant initializer")
}

func isPtrOrArray(t cc.Type) bool { return t.Kind() == cc.Ptr || t.Kind() == cc.Array }

// staticMember is the address of the member x of a static structure or
// union: s.m, or p->m with p an address constant.
func (m *module) staticMember(x *cc.PostfixExpression) (uint32, int64, error) {
	f := x.Field()
	if f == nil {
		return 0, 0, unsupported(x, "member")
	}
	if f.IsBitfield() {
		return 0, 0, unsupported(x, "address of a bit-field")
	}
	base := x.PostfixExpression.Type()
	if x.Case == cc.PostfixExpressionPSelect {
		base = elemOf(base)
	}
	if hasVLA(base) {
		return 0, 0, unsupported(x, "member of a structure with a variable-length array")
	}
	var sym uint32
	var addend int64
	var err error
	if x.Case == cc.PostfixExpressionSelect {
		sym, addend, err = m.staticLvalue(x.PostfixExpression)
	} else {
		sym, addend, err = m.staticAddr(x.PostfixExpression)
	}
	return sym, addend + f.Offset(), err
}

// staticLvalue is the address of a static lvalue: x, a[k], *(&…).
func (m *module) staticLvalue(e cc.ExpressionNode) (uint32, int64, error) {
	e = strip(e)
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		if x.Case == cc.PrimaryExpressionString {
			return m.staticAddr(x)
		}
		if x.Case == cc.PrimaryExpressionIdent {
			if d, ok := x.ResolvedTo().(*cc.Declarator); ok && d.StorageDuration() == cc.Static && !d.IsParam() {
				return m.staticObject(x, d)
			}
		}
	case *cc.PostfixExpression:
		if x.Case == cc.PostfixExpressionComplit {
			sym, err := m.staticComplit(x)
			return sym, 0, err
		}
		if x.Case == cc.PostfixExpressionIndex {
			k, ok := intValue(x.ExpressionList)
			if ok {
				// The element's size from the indexed operand: x's own type
				// may be the decayed pointer (see undecayed).
				sym, addend, err := m.staticAddr(x.PostfixExpression)
				return sym, addend + k*elemOf(x.PostfixExpression.Type()).Size(), err
			}
		}
		if x.Case == cc.PostfixExpressionSelect || x.Case == cc.PostfixExpressionPSelect {
			// &s.m and &p->m: the structure's address plus the member's
			// offset (C11 6.6p9), as memberAddr computes it at run time.
			return m.staticMember(x)
		}
	case *cc.UnaryExpression:
		if x.Case == cc.UnaryExpressionDeref {
			return m.staticAddr(x.CastExpression)
		}
	}
	return 0, 0, unsupported(e, "non-constant initializer")
}

// staticObject returns the symbol of a static object, file-scope or not.
func (m *module) staticObject(n cc.Node, d *cc.Declarator) (uint32, int64, error) {
	if d.Type().Kind() == cc.Function {
		// A function's address is a table index, not a memory address:
		// f + 1 or &f[0] as a constant is not one we compile.
		return 0, 0, unsupported(n, "function address in an address constant")
	}
	if d.Linkage() == cc.None {
		ds, ok := m.locals[d]
		if !ok {
			// __func__, whose declaration items leaves out: it is defined
			// on its first use (C11 6.4.2.2p1: as if declared
			// `static const char __func__[] = "name";`).
			id := m.funcNames[d]
			if id == nil {
				return 0, 0, unsupported(n, "static local "+d.Name())
			}
			if err := m.staticLocal(m.fn, d, id); err != nil {
				return 0, 0, err
			}
			ds = m.locals[d]
		}
		return ds.sym, 0, nil
	}
	ds, err := m.global(n, d)
	if err != nil {
		return 0, 0, err
	}
	return ds.sym, 0, nil
}

// frameSlot allocates size bytes at align in the frame.
func (g *fgen) frameSlot(size int64, align int) int64 {
	a := int64(max(align, 1))
	off := (g.frameSize + a - 1) &^ (a - 1)
	g.frameSize = off + size
	return off
}

// prologue returns the code that sets the frame up, to put before the
// entry block: top = __stack_pointer; fp = top - size; __stack_pointer = fp;
// then the address-taken parameters are copied to their slots.
func (g *fgen) prologue() *block {
	b := &block{}
	saved := g.cur
	g.cur = b
	size := (g.frameSize + 15) &^ 15 // the stack pointer stays 16-aligned
	sp := g.m.stackPointer()
	g.op(opGlobalGet)
	g.reloc(wasm.RelocGlobalIndexLEB, sp)
	g.op(opLocalTee)
	g.uleb(uint64(g.top))
	g.constant(size, intScalar)
	g.op(opI32Sub, opLocalTee)
	g.uleb(uint64(g.fp))
	g.op(opGlobalSet)
	g.reloc(wasm.RelocGlobalIndexLEB, sp)
	for _, p := range g.spilled {
		g.slotAddress(p.slot)
		g.op(opLocalGet)
		g.uleb(uint64(p.param))
		if p.narrow {
			g.narrowParam(p.from, p.s)
		}
		op, align := p.s.store()
		g.op(op)
		g.uleb(uint64(align))
		g.uleb(0)
	}
	g.cur = saved
	return b
}

// epilogue restores the stack pointer before a return.
func (g *fgen) epilogue() {
	if !g.frame {
		return
	}
	g.op(opLocalGet)
	g.uleb(uint64(g.top))
	g.op(opGlobalSet)
	g.reloc(wasm.RelocGlobalIndexLEB, g.m.stackPointer())
}

// slotAddress pushes fp + off.
func (g *fgen) slotAddress(off int64) {
	g.op(opLocalGet)
	g.uleb(uint64(g.fp))
	if off != 0 {
		g.constant(off, intScalar)
		g.op(opI32Add)
	}
}

// addr pushes the address of the lvalue e, or of the array or string
// literal it designates.
func (g *fgen) addr(e cc.ExpressionNode) error {
	if err := g.enter(e); err != nil {
		return err
	}
	defer func() { g.depth-- }()
	e = strip(e)
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		switch x.Case {
		case cc.PrimaryExpressionString:
			v, ok := x.Value().(cc.StringValue)
			if !ok {
				return unsupported(x, "wide string literal")
			}
			g.op(opI32Const)
			g.reloc(wasm.RelocMemoryAddrSLEB, g.m.stringLiteral(string(v), literalSize(v)))
			return nil
		case cc.PrimaryExpressionIdent:
			d, ok := x.ResolvedTo().(*cc.Declarator)
			if !ok {
				break
			}
			if off, ok := g.slots[d]; ok {
				g.slotAddress(off)
				return nil
			}
			if i, ok := g.vlaBase[d]; ok {
				g.op(opLocalGet)
				g.uleb(uint64(i))
				return nil
			}
			if i, ok := g.refs[d]; ok {
				g.op(opLocalGet)
				g.uleb(uint64(i))
				return nil
			}
			if _, ok := g.vars[d]; ok {
				return unsupported(x, "address of a register local")
			}
			if d.StorageDuration() != cc.Static || d.IsParam() {
				return unsupported(x, "object without storage")
			}
			sym, _, err := g.m.staticObject(x, d)
			if err != nil {
				return err
			}
			g.op(opI32Const)
			g.reloc(wasm.RelocMemoryAddrSLEB, sym)
			return nil
		}
	case *cc.UnaryExpression:
		if x.Case == cc.UnaryExpressionDeref {
			if ap, t, ok := vaArgOf(x.CastExpression); ok {
				return g.vaArg(x, ap, t)
			}
			return g.ptrValue(x.CastExpression)
		}
		if (x.Case == cc.UnaryExpressionReal || x.Case == cc.UnaryExpressionImag) && (isCx(x.UnaryExpression.Type()) || isLDCx(x.UnaryExpression.Type())) {
			// __real__ z and __imag__ z designate the parts of z (GNU).
			return g.cxPartAddr(x.UnaryExpression, x.Case == cc.UnaryExpressionImag)
		}
	case *cc.PostfixExpression:
		switch x.Case {
		case cc.PostfixExpressionComplit:
			return g.complit(x)
		case cc.PostfixExpressionSelect, cc.PostfixExpressionPSelect:
			if f := x.Field(); f != nil && f.IsBitfield() {
				// A bit-field has no address (C11 6.5.3.2p1); its value
				// goes through a target (bitfield.go).
				return unsupported(x, "address of a bit-field")
			}
			return g.memberAddr(x)
		}
		if x.Case == cc.PostfixExpressionIndex {
			if v, i := x.PostfixExpression, x.ExpressionList; isVec(v.Type()) || isVec(i.Type()) {
				// v[i] designates element i of the vector v (vec.go).
				if !isVec(v.Type()) {
					v, i = i, v
				}
				if err := g.aggAddr(v); err != nil {
					return err
				}
				_, size, _, ok := vecElem(v.Type())
				if !ok {
					return unsupported(x, "vector of "+typeName(v.Type()))
				}
				if err := g.offset(i, size); err != nil {
					return err
				}
				g.op(opI32Add)
				return nil
			}
			// E1[E2] is *(E1 + E2); either operand may be the pointer.
			p, i := x.PostfixExpression, x.ExpressionList
			if !isPtrOrArray(p.Type()) {
				p, i = i, p
			}
			if err := g.ptrValue(p); err != nil {
				return err
			}
			// The element's size comes from what p points to: cc/v4 types
			// m[i] of int m[3][4] as the decayed int *, not as int[4].
			if err := g.scaled(i, p.Type(), elemOf(p.Type()).Size()); err != nil {
				return err
			}
			g.op(opI32Add)
			return nil
		}
	}
	return unsupported(e, "lvalue "+exprCase(e))
}

// exprCase names the production of e, so that a refusal counts the kinds
// of expression apart.
func exprCase(e cc.ExpressionNode) string {
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		return x.Case.String()
	case *cc.PostfixExpression:
		return x.Case.String()
	case *cc.UnaryExpression:
		return x.Case.String()
	case *cc.CastExpression:
		return x.Case.String()
	case *cc.ConditionalExpression:
		return x.Case.String()
	case *cc.AssignmentExpression:
		return x.Case.String()
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", e), "*cc.")
}

// complit pushes the address of a compound literal in a function (C11
// 6.5.2.5): an object with automatic storage for the enclosing block, a
// frame slot of its own, initialised each time the expression is
// evaluated (p5, p16), the members it does not name zero (p7 via 6.7.9).
func (g *fgen) complit(x *cc.PostfixExpression) error {
	t := undecayed(x.Type()) // (int[2]){…} may be typed already decayed
	if t.IsIncomplete() || t.Size() < 0 {
		return unsupported(x, "compound literal of incomplete type")
	}
	if !storable(t) {
		return unsupported(x, "compound literal of type "+typeName(t))
	}
	if t.Size() > maxObject {
		return unsupported(x, "compound literal larger than the limit")
	}
	slot, ok := g.complits[x]
	if !ok {
		slot = g.frameSlot(t.Size(), t.Align())
		g.complits[x] = slot
	}
	g.slotAddress(slot)
	g.constant(0, intScalar)
	g.constant(t.Size(), intScalar)
	g.op(0xfc, 11, 0) // memory.fill: what the list does not name is zero
	for l := x.InitializerList; l != nil; l = l.InitializerList {
		if err := g.localInit(l.Initializer, slot); err != nil {
			return err
		}
	}
	g.slotAddress(slot)
	return nil
}

// staticComplit returns the symbol of a compound literal at file scope,
// which has static storage duration (C11 6.5.2.5p5), in a segment of its
// own named as clang names it (.compoundliteral.N).
func (m *module) staticComplit(x *cc.PostfixExpression) (uint32, error) {
	if ds, ok := m.complits[x]; ok {
		return ds.sym, nil
	}
	t := undecayed(x.Type())
	if t.IsIncomplete() || t.Size() < 0 {
		return 0, unsupported(x, "compound literal of incomplete type")
	}
	if !storable(t) {
		return 0, unsupported(x, "compound literal of type "+typeName(t))
	}
	if t.Size() > maxObject {
		return 0, unsupported(x, "compound literal larger than the limit")
	}
	if err := m.room(x, t.Size()); err != nil {
		return 0, err
	}
	name := fmt.Sprintf(".compoundliteral.%d", len(m.complits))
	idx := m.addSegment(wasm.Segment{Name: ".data." + name, Align: alignLog2(max(t.Align(), 1)), Init: make([]byte, t.Size())})
	ds := &dataSym{defined: true, seg: idx}
	ds.sym = m.symbol(wasm.Symbol{Kind: wasm.SymData, Flags: wasm.SymBindingLocal, Name: name, Index: uint32(idx), Size: uint32(t.Size())})
	m.complits[x] = ds
	if err := m.initSegment(idx, initializers(x.InitializerList)...); err != nil {
		return 0, err
	}
	return ds.sym, nil
}

// memberAddr pushes the address of E.m or E->m (C11 6.5.2.3): the member's
// offset from the address of the structure or union. For a bit-field it is
// the address of its storage unit.
func (g *fgen) memberAddr(x *cc.PostfixExpression) error {
	f := x.Field()
	if f == nil {
		return unsupported(x, "member")
	}
	base := x.PostfixExpression.Type()
	if x.Case == cc.PostfixExpressionPSelect {
		base = elemOf(base)
	}
	if hasVLA(base) {
		return unsupported(x, "member of a structure with a variable-length array")
	}
	var err error
	if x.Case == cc.PostfixExpressionSelect {
		err = g.aggAddr(x.PostfixExpression)
	} else {
		err = g.ptrValue(x.PostfixExpression)
	}
	if err != nil {
		return err
	}
	if off := f.Offset(); off != 0 {
		g.constant(off, intScalar)
		g.op(opI32Add)
	}
	return nil
}

// aggAddr pushes the address of a structure or union value: an lvalue's
// object, or a frame temporary holding the result of a call, an assignment,
// E1 ? E2 : E3, a comma expression or a statement expression.
func (g *fgen) aggAddr(e cc.ExpressionNode) error {
	if err := g.enter(e); err != nil {
		return err
	}
	defer func() { g.depth-- }()
	if isCx(e.Type()) {
		if done, err := g.cxComputed(e); done {
			return err
		}
	}
	if isLDCx(e.Type()) {
		if done, err := g.ldcxComputed(e); done {
			return err
		}
	}
	if isVec(e.Type()) {
		if done, err := g.vecComputed(e); done {
			return err
		}
	}
	e = strip(e)
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		if x.Case == cc.PrimaryExpressionStmt {
			return g.stmtExprAgg(x)
		}
	case *cc.CastExpression:
		if u, ok := x.Type().(*cc.UnionType); ok && x.Case == cc.CastExpressionCast {
			return g.unionCast(x, u)
		}
	case *cc.PostfixExpression:
		if x.Case == cc.PostfixExpressionCall {
			var slot int64
			if err := g.callAgg(x, &slot); err != nil {
				return err
			}
			g.slotAddress(slot)
			return nil
		}
	case *cc.AssignmentExpression:
		switch x.Case {
		case cc.AssignmentExpressionCond:
			return g.aggAddr(x.ConditionalExpression)
		case cc.AssignmentExpressionAssign:
			return g.aggAssign(x, true)
		}
		return unsupported(x, "assignment "+x.Case.String()+" of a structure")
	case *cc.ConditionalExpression:
		if x.Case == cc.ConditionalExpressionLOr {
			break
		}
		// A structure or union result has a middle operand: x of `x ?: y`
		// must be scalar (the front end refuses a condition that is not), so
		// the two arms could not have one type.
		if err := g.condition(x.LogicalOrExpression); err != nil {
			return err
		}
		g.op(opIf, byte(wasm.I32))
		if err := g.aggAddr(x.ExpressionList); err != nil {
			return err
		}
		g.op(opElse)
		if err := g.aggAddr(x.ConditionalExpression); err != nil {
			return err
		}
		g.op(opEnd)
		return nil
	case *cc.ExpressionList:
		for l := x; l != nil; l = l.ExpressionList {
			if l.ExpressionList == nil {
				return g.aggAddr(l.AssignmentExpression)
			}
			if err := g.effect(l.AssignmentExpression); err != nil {
				return err
			}
		}
	}
	return g.addr(e)
}

// unionCast compiles (U)e, GNU C's cast to a union (GCC manual, Cast to a
// Union Type): a union of type U whose member of e's type holds e's value.
// It pushes the address of a zeroed frame temporary with that member
// stored; the bytes the member does not cover are zero, as in a union
// initialised from that member.
func (g *fgen) unionCast(x *cc.CastExpression, u *cc.UnionType) error {
	e := x.CastExpression
	var f *cc.Field
	for i := range u.NumFields() {
		if m := u.FieldByIndex(i); m != nil && !m.IsBitfield() && m.Type().IsCompatible(e.Type()) {
			f = m
			break
		}
	}
	if f == nil {
		return unsupported(x, "cast of "+typeName(e.Type())+" to a union without a member of its type")
	}
	if isLD(f.Type()) || isLDCx(f.Type()) || isI128(f.Type()) {
		return unsupported(x, "cast of "+typeName(e.Type())+" to a union")
	}
	slot := g.frameSlot(u.Size(), u.Align())
	g.slotAddress(slot)
	g.constant(0, intScalar)
	g.constant(u.Size(), intScalar)
	g.op(0xfc, 11, 0) // memory.fill
	g.slotAddress(slot)
	if f.Offset() != 0 {
		g.constant(f.Offset(), intScalar)
		g.op(opI32Add)
	}
	if s, ok := scalarOf(f.Type()); ok {
		if err := g.operand(e, s); err != nil {
			return err
		}
		op, align := s.store()
		g.memargOff(op, align, 0)
	} else {
		if err := g.aggAddrAs(e, f.Type()); err != nil {
			return err
		}
		g.constant(f.Type().Size(), intScalar)
		g.op(0xfc, 10, 0, 0) // memory.copy
	}
	g.slotAddress(slot)
	return nil
}

// aggAssign compiles E1 = E2 for structures and unions: E2 first, as for
// scalars, then a copy of its bytes over E1's. With want, it leaves E1's
// address.
func (g *fgen) aggAssign(x *cc.AssignmentExpression, want bool) error {
	t := x.UnaryExpression.Type()
	if t.IsIncomplete() {
		return unsupported(x, "assignment of an incomplete type")
	}
	if err := g.aggAddrAs(x.AssignmentExpression, t); err != nil {
		return err
	}
	src := g.local(wasm.I32)
	g.op(opLocalSet)
	g.uleb(uint64(src))
	if err := g.addr(x.UnaryExpression); err != nil {
		return err
	}
	var dst uint32
	if want {
		dst = g.local(wasm.I32)
		g.op(opLocalTee)
		g.uleb(uint64(dst))
	}
	g.op(opLocalGet)
	g.uleb(uint64(src))
	g.constant(t.Size(), intScalar)
	g.op(0xfc, 10, 0, 0) // memory.copy
	if want {
		g.op(opLocalGet)
		g.uleb(uint64(dst))
	}
	return nil
}

// elemOf is the type a pointer or array type has elements of.
func elemOf(t cc.Type) cc.Type {
	switch x := t.(type) {
	case *cc.PointerType:
		return undecayed(x.Elem())
	case *cc.ArrayType:
		return x.Elem()
	}
	return t
}

// designatesArray reports whether e designates an array object, which
// converts to its address (C11 6.3.2.1p3). cc/v4 often types such an
// operand already decayed, so the object is found from the declarator, or
// from what the indexed or dereferenced pointer points to.
func designatesArray(e cc.ExpressionNode) bool {
	if e.Type().Kind() == cc.Array {
		return true
	}
	e = strip(e)
	switch x := e.(type) {
	case *cc.PrimaryExpression:
		switch x.Case {
		case cc.PrimaryExpressionString:
			return true
		case cc.PrimaryExpressionIdent:
			d, ok := x.ResolvedTo().(*cc.Declarator)
			return ok && d.Type().Kind() == cc.Array
		}
	case *cc.PostfixExpression:
		if x.Case == cc.PostfixExpressionComplit {
			return undecayed(x.Type()).Kind() == cc.Array
		}
		if (x.Case == cc.PostfixExpressionSelect || x.Case == cc.PostfixExpressionPSelect) && x.Field() != nil {
			return x.Field().Type().Kind() == cc.Array
		}
		if x.Case == cc.PostfixExpressionIndex {
			p := x.PostfixExpression
			if !isPtrOrArray(p.Type()) {
				p = x.ExpressionList
			}
			return elemOf(p.Type()).Kind() == cc.Array
		}
	case *cc.UnaryExpression:
		if x.Case == cc.UnaryExpressionDeref {
			return elemOf(x.CastExpression.Type()).Kind() == cc.Array
		}
	}
	return false
}

// ptrValue pushes the value of an expression of pointer type, or the
// address of one that designates an array (C11 6.3.2.1p3).
func (g *fgen) ptrValue(e cc.ExpressionNode) error {
	if designatesArray(e) {
		return g.addr(e)
	}
	from, err := g.rvalue(e)
	if err != nil {
		return err
	}
	if !from.ptr {
		g.convert(from, scalar{vt: wasm.I32, bits: 32})
	}
	return nil
}

// offset pushes the integer e times size, as a 32-bit address offset.
func (g *fgen) offset(e cc.ExpressionNode, size int64) error {
	from, err := g.rvalue(e)
	if err != nil {
		return err
	}
	g.convert(from, intScalar)
	if size != 1 {
		g.constant(size, intScalar)
		g.op(opI32Mul)
	}
	return nil
}

// memoryLocal gives a local that lives in memory its frame slot and runs
// its initialiser: an aggregate is zeroed (memory.fill), then each leaf is
// stored, as C11 6.7.9p21 leaves the rest of the object zero.
func (g *fgen) memoryLocal(d *cc.Declarator, id *cc.InitDeclarator) error {
	t := d.Type()
	if a, ok := t.(*cc.ArrayType); ok && a.IsVLA() {
		return g.vlaLocal(d, id, a)
	}
	size, err := objectSize(d, id, false)
	if err != nil {
		return err
	}
	if !storable(t) {
		return unsupported(d, "local of type "+typeName(t))
	}
	if size > maxObject {
		return unsupported(d, "local larger than the limit")
	}
	slot, ok := g.slots[d]
	if !ok {
		slot = g.frameSlot(size, max(t.Align(), d.Alignas()))
		g.slots[d] = slot
	}
	if id.Case != cc.InitDeclaratorInit {
		return nil
	}
	if _, scalar := scalarOf(t); !scalar {
		g.slotAddress(slot)
		g.constant(0, intScalar)
		g.constant(size, intScalar)
		g.op(0xfc, 11, 0) // memory.fill
	}
	return g.localInit(id.Initializer, slot)
}

// objectSize is the size of the object d defines. An array of unknown size
// takes it from its initialiser (C11 6.7.9p22): a string literal's length
// and NUL for char s[] = "…", which cc/v4 types as the decayed pointer, or
// the braced list's type; GNU C's `int d[][8] = {}` has size 0.
func objectSize(d *cc.Declarator, id *cc.InitDeclarator, static bool) (int64, error) {
	t := d.Type()
	if size := t.Size(); size >= 0 && !t.IsIncomplete() {
		if id.Case == cc.InitDeclaratorInit {
			return tailSize(d, id.Initializer, size, static)
		}
		return size, nil
	}
	if id.Case != cc.InitDeclaratorInit {
		return 0, unsupported(d, "object of incomplete type")
	}
	in := id.Initializer
	if v, ok := stringValue(in.AssignmentExpression); ok && in.AssignmentExpression != nil {
		return literalSize(cc.StringValue(v)) * elemOf(t).Size(), nil
	}
	if size := in.Type().Size(); size > 0 && !in.Type().IsIncomplete() {
		return size, nil
	}
	if in.InitializerList == nil {
		return 0, nil
	}
	return 0, unsupported(d, "object whose size the initializer does not give")
}

// tailSize is the storage of the object d, of size bytes without a tail, when
// its initializer in gives the flexible array member of its structure
// elements: GCC's static initialization of a flexible array member (GCC
// manual, Zero Length), which clang accepts for the outermost structure of an
// object of static storage duration only. sizeof the object stays size; the
// storage is the member's offset plus the elements it was given, rounded up to
// the alignment of the structure (cc computes it on a copy of the type). A
// nested structure, an array of them, a union member, and an automatic object
// are refused, as clang refuses them ("initialization of flexible array member
// is not allowed"). The result is bounded by maxObject.
func tailSize(d *cc.Declarator, in *cc.Initializer, size int64, static bool) (int64, error) {
	structs := in.FlexibleInits()
	if len(structs) == 0 {
		return size, nil
	}
	if !static {
		return 0, unsupported(d, "initializer of a flexible array member in an automatic object")
	}
	st, ok := in.Type().(*cc.StructType)
	if !ok || len(structs) != 1 || structs[0] != cc.Type(st) {
		return 0, unsupported(d, "initializer of a flexible array member that is not the outermost structure of the object")
	}
	if total := st.Size(); total > maxObject {
		return 0, unsupported(d, "flexible array member initializer larger than the limit")
	} else if total >= size {
		return total, nil
	}
	return 0, unsupported(d, "flexible array member initializer of an unrepresentable size")
}

// localInit stores the leaves of an initialiser into the object at slot.
func (g *fgen) localInit(in *cc.Initializer, slot int64) error {
	if in.AssignmentExpression == nil {
		for l := in.InitializerList; l != nil; l = l.InitializerList {
			if err := g.localInit(l.Initializer, slot); err != nil {
				return err
			}
		}
		return nil
	}
	if bitfieldLeaf(in) {
		u, err := unitOf(in, in.Field())
		if err != nil {
			return err
		}
		a := g.local(wasm.I32)
		g.slotAddress(slot + in.Offset())
		g.op(opLocalSet)
		g.uleb(uint64(a))
		from, err := g.rvalue(in.AssignmentExpression)
		if err != nil {
			return err
		}
		v := g.local(u.s.vt)
		g.convert(from, u.field())
		g.op(opLocalSet)
		g.uleb(uint64(v))
		g.insert(u, a, v)
		return nil
	}
	t, e := in.Type(), in.AssignmentExpression
	for i := range in.Len() {
		at := slot + in.Offset() + i*t.Size()
		if a, ok := t.(*cc.ArrayType); ok {
			// wchar_t s[N] = L"…": copy the literal's elements, at most N.
			if b, ok := wideBytes(e); ok {
				g.slotAddress(at)
				g.op(opI32Const)
				g.reloc(wasm.RelocMemoryAddrSLEB, g.m.stringLiteral(string(b), int64(len(b))))
				g.constant(min(t.Size(), int64(len(b))), intScalar)
				g.op(0xfc, 10, 0, 0) // memory.copy
				continue
			}
			// char s[N] = "…": copy the literal, at most N bytes.
			v, ok := stringValue(e)
			if !ok || a.Elem().Size() != 1 {
				return unsupported(e, "array initializer")
			}
			g.slotAddress(at)
			if err := g.addr(e); err != nil {
				return err
			}
			g.constant(min(t.Size(), literalSize(cc.StringValue(v))), intScalar)
			g.op(0xfc, 10, 0, 0) // memory.copy
			continue
		}
		if isAggregate(t) {
			// struct S b = a: a copy of the value's bytes.
			g.slotAddress(at)
			if err := g.aggAddrAs(e, t); err != nil {
				return err
			}
			g.constant(t.Size(), intScalar)
			g.op(0xfc, 10, 0, 0) // memory.copy
			continue
		}
		if isLD(t) || isI128(t) {
			g.slotAddress(at)
			if err := g.quadAddr(e, t); err != nil {
				return err
			}
			g.constant(quadSize, intScalar)
			g.op(0xfc, 10, 0, 0) // memory.copy
			continue
		}
		s, ok := scalarOf(t)
		if !ok {
			return unsupported(e, "initializer of type "+typeName(t))
		}
		g.slotAddress(at)
		if err := g.operand(e, s); err != nil {
			return err
		}
		op, align := s.store()
		g.memarg(op, align)
	}
	return nil
}

// narrowedParam is an old-style parameter kept in a local: the promoted
// wasm parameter from, narrowed from fs to ts into the local to.
type narrowedParam struct {
	from, to uint32
	fs, ts   scalar
}

// spilledParam is an address-taken parameter copied to the frame.
type spilledParam struct {
	param uint32
	slot  int64
	s     scalar
	// from is what the wasm parameter holds when it is a promoted old-style
	// one (unproto.go, knrPromote): it is narrowed to s before the store.
	from   scalar
	narrow bool
}
