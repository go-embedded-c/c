package wasmgen

import (
	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/wasm"
)

// A function is lowered to a control-flow graph of basic blocks; each
// block holds straight-line wasm code (its "actions") and ends in a jump, a
// conditional on the i32 its code leaves on the stack, or nothing (its code
// returned). structure.go turns the graph into structured wasm.
type block struct {
	code   []byte
	relocs []wasm.Reloc
	calls  []callSite // offsets in code
	term   termKind
	succ   []*block // jump: [t]; cond: [true, false]

	// set by the structurer
	rpo   int // reverse postorder number, 0 for the entry; -1 if unreachable
	preds []*block
	idom  *block
	kids  []*block
}

type termKind int

const (
	termNone termKind = iota // not terminated yet
	termJump
	termCond
	termReturn // the code ends in return (or unreachable)
)

// fgen compiles one function body.
type fgen struct {
	m       *module
	fn      int // in m.o.Funcs
	result  scalar
	void    bool
	blocks  []*block
	cur     *block
	nparams uint32
	locals  []wasm.ValType // after the parameters
	vars    map[*cc.Declarator]uint32
	depth   int
	pins    map[cc.ExpressionNode]pin // the first operands of ?: being compiled (elvis.go)

	breaks    []*block // innermost last
	continues []*block
	cases     map[*cc.LabeledStatement]*block
	labels    map[string]*block // goto targets, by name
	declared  map[string]bool   // names of `__label__` declarations
	dispatch  *block            // the target of every goto *, when there is one (labeladdr.go)
	target    uint32            // the local holding the address a goto * jumps to

	irrLabel    uint32 // the label of the dispatch blocks of irreducible loops (irreducible.go)
	hasIrrLabel bool

	// The linear-stack frame (mem.go), when the function needs one.
	frame     bool
	fp, top   uint32 // locals: the frame's base, and __stack_pointer on entry
	frameSize int64
	slots     map[*cc.Declarator]int64 // objects in the frame, by offset
	spilled   []spilledParam
	narrowed  []narrowedParam                 // old-style parameters narrowed on entry
	refs      map[*cc.Declarator]uint32       // parameters passed by address: the local holding it
	sig       sig                             // the function's lowered signature
	name      string                          // the function's, for its static locals' symbols
	complits  map[*cc.PostfixExpression]int64 // compound literals' frame slots
	variadic  bool                            // the function takes `...`
	va        uint32                          // then, the parameter with its varargs buffer

	// Variable-length arrays (vla.go).
	vlas       []vla                        // the live ones, innermost last
	vlaBase    map[*cc.Declarator]uint32    // the local holding each one's address
	scopeDepth map[*block]int               // len(vlas) where a break or continue target is entered
	labelVLAs  map[string][]*cc.Declarator  // the ones in scope at each label
	strides    map[cc.ExpressionNode]uint32 // the local holding the element size of a pointer to a VLA, by its first variable dimension
}

func (g *fgen) op(b ...byte) { g.cur.code = append(g.cur.code, b...) }

func (g *fgen) uleb(v uint64) { g.cur.code = wasm.AppendULEB(g.cur.code, v) }

func (g *fgen) sleb(v int64) { g.cur.code = wasm.AppendSLEB(g.cur.code, v) }

// reloc appends a 5-byte immediate relocated against sym.
func (g *fgen) reloc(t wasm.RelocType, sym uint32) {
	g.cur.relocs = append(g.cur.relocs, wasm.Reloc{Type: t, Offset: uint32(len(g.cur.code)), Symbol: sym})
	g.cur.code = wasm.AppendPaddedULEB(g.cur.code, 0)
}

// local allocates a local of type vt.
func (g *fgen) local(vt wasm.ValType) uint32 {
	g.locals = append(g.locals, vt)
	return g.nparams + uint32(len(g.locals)-1)
}

func (g *fgen) newBlock() *block {
	b := &block{}
	g.blocks = append(g.blocks, b)
	return b
}

// jump ends the current block with a jump to to and continues in to.
func (g *fgen) jump(to *block) {
	g.endJump(to)
	g.cur = to
}

func (g *fgen) endJump(to *block) {
	if g.cur.term == termNone {
		g.cur.term, g.cur.succ = termJump, []*block{to}
	}
}

// branch ends the current block on the i32 its code pushed.
func (g *fgen) branch(t, f *block) {
	g.cur.term, g.cur.succ = termCond, []*block{t, f}
}

// dead continues after a return, break, continue: what follows is
// unreachable until a jump target, and lands in a block nothing enters.
func (g *fgen) dead() { g.cur = g.newBlock() }

func (m *module) function(fd *cc.FunctionDefinition) error {
	d := fd.Declarator
	f := m.funcs[d.Name()]
	ft, ok := d.Type().(*cc.FunctionType)
	if !ok || f == nil {
		return unsupported(d, "function definition of type "+typeName(d.Type()))
	}
	m.fn = d.Name()
	if cs := fd.CompoundStatement; cs != nil {
		for l := cs.BlockItemList; l != nil; l = l.BlockItemList {
			if bi := l.BlockItem; isFuncName(bi) {
				id := bi.Declaration.InitDeclaratorList.InitDeclarator
				if m.funcNames == nil {
					m.funcNames = map[*cc.Declarator]*cc.InitDeclarator{}
				}
				m.funcNames[id.Declarator] = id
			}
		}
	}
	g := &fgen{m: m, fn: f.pos, name: d.Name(), complits: map[*cc.PostfixExpression]int64{}, vars: map[*cc.Declarator]uint32{}, void: f.result == nil, sig: f.sig,
		cases: map[*cc.LabeledStatement]*block{}, labels: map[string]*block{}, slots: map[*cc.Declarator]int64{}, refs: map[*cc.Declarator]uint32{}}
	if !g.void {
		g.result = *f.result
	}
	// The wasm parameters: the sret pointer first, then each parameter
	// that is passed at all.
	var idx uint32
	if f.sret != nil {
		idx++
	}
	for _, p := range f.params {
		switch p.pass {
		case passIgnored:
		case passQuad:
			g.nparams += 2
		default:
			g.nparams++
		}
	}
	g.nparams += idx
	if f.variadic {
		g.nparams++
	}
	// Every function has a frame on the linear stack: objects whose address
	// is taken, arrays, aggregates, and the temporaries of calls live in it.
	g.frame = true
	g.fp, g.top = g.local(wasm.I32), g.local(wasm.I32)
	for i, p := range params(ft) {
		dp := p.Declarator
		cp := f.params[i]
		if dp == nil {
			// An unnamed parameter (void f(int)) takes its place in the
			// wasm signature and names nothing; the caller still passes it.
			switch cp.pass {
			case passIgnored:
			case passQuad:
				idx += 2
			default:
				idx++
			}
			continue
		}
		switch cp.pass {
		case passIgnored:
			g.slots[dp] = g.frameSlot(0, 1)
		case passIndirect:
			// The caller passed the address of its copy: the parameter is
			// that object.
			g.refs[dp] = idx
			idx++
		case passQuad:
			// A long double arrives as two i64; the parameter is the
			// 16-byte object they are spilled to.
			slot := g.frameSlot(quadSize, 16)
			g.slots[dp] = slot
			g.spilled = append(g.spilled, spilledParam{param: idx, slot: slot, s: s64}, spilledParam{param: idx + 1, slot: slot + 8, s: s64})
			idx += 2
		default:
			ds := declaredScalar(cp) // cp.s, unless an old-style parameter is promoted
			switch {
			case isAggregate(cp.t) || dp.AddressTaken():
				size := max(cp.t.Size(), int64(ds.bits/8))
				slot := g.frameSlot(size, max(cp.t.Align(), ds.bits/8))
				g.slots[dp] = slot
				g.spilled = append(g.spilled, spilledParam{param: idx, slot: slot, s: ds, from: cp.s, narrow: ds != cp.s})
			case ds != cp.s:
				v := idx
				if ds.vt != cp.s.vt {
					v = g.local(ds.vt)
				}
				g.vars[dp] = v
				g.narrowed = append(g.narrowed, narrowedParam{from: idx, to: v, fs: cp.s, ts: ds})
			default:
				g.vars[dp] = idx
			}
			idx++
		}
	}
	if f.variadic {
		g.va, g.variadic = idx, true // the address of the caller's buffer
	}
	g.cur = g.newBlock()
	for _, n := range g.narrowed {
		// C17 6.9.1p10: the promoted argument is converted to the declared type.
		g.op(opLocalGet)
		g.uleb(uint64(n.from))
		g.narrowParam(n.fs, n.ts)
		g.op(opLocalSet)
		g.uleb(uint64(n.to))
	}
	// The size expressions of a parameter declared as an array (int
	// b[a++]) are evaluated on entry (C11 6.9.1p10), for their effects:
	// the parameter itself is adjusted to a pointer.
	// A parameter whose pointee is variably modified evaluates the
	// dimensions of the pointee in paramStride, and here only the adjusted
	// outermost one (the array declarator that names the identifier).
	for _, p := range params(ft) {
		if p.Declarator == nil {
			continue
		}
		pointee := pointsToVLA(p.Declarator.Type())
		for dd := p.Declarator.DirectDeclarator; dd != nil; dd = dd.DirectDeclarator {
			switch dd.Case {
			case cc.DirectDeclaratorArr, cc.DirectDeclaratorStaticArr, cc.DirectDeclaratorArrStatic:
				if pointee && (dd.DirectDeclarator == nil || dd.DirectDeclarator.Case != cc.DirectDeclaratorIdent) {
					continue
				}
				if e := dd.AssignmentExpression; e != nil && !e.Pure() {
					if err := g.effect(e); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, p := range params(ft) {
		if p.Declarator == nil {
			continue
		}
		if err := g.paramStride(p.Declarator); err != nil {
			return err
		}
	}
	g.labelVLAs = vlaLabels(fd.CompoundStatement)
	if err := g.compound(fd.CompoundStatement); err != nil {
		return err
	}
	// Falling off the end: main returns 0 (C11 5.1.2.2.3); for another
	// function the value is unusable, and any value will do.
	g.ret()
	g.dispatchBlocks()
	if g.frame {
		// The frame size is known now: put the prologue before the entry
		// block's code, moving its relocations and call sites.
		p, entry := g.prologue(), g.blocks[0]
		shift := uint32(len(p.code))
		for i := range entry.relocs {
			entry.relocs[i].Offset += shift
		}
		for i := range entry.calls {
			entry.calls[i].offset += shift
		}
		entry.code = append(p.code, entry.code...)
		entry.relocs = append(p.relocs, entry.relocs...)
	}
	body, calls, err := g.structure(d, nil)
	if err != nil {
		return err
	}
	if len(body.code) > m.lim.MaxFunctionBytes {
		return unsupported(d, "function larger than the limit")
	}
	if err := m.room(d, int64(len(body.code))); err != nil {
		return err
	}
	m.used += int64(len(body.code))
	for _, c := range calls {
		c.fn = f.pos
		m.calls = append(m.calls, c)
	}
	m.o.Funcs[f.pos].Body = body.code
	m.o.Funcs[f.pos].Locals = g.locals
	m.o.Funcs[f.pos].Relocs = body.relocs
	return nil
}

// ret ends the current block with a return of nothing or zero.
func (g *fgen) ret() {
	if g.cur.term != termNone {
		return
	}
	if !g.void {
		g.zero(g.result)
	}
	g.epilogue()
	g.op(opReturn)
	g.cur.term = termReturn
}

func (g *fgen) zero(s scalar) {
	if s.isFloat {
		g.constF(0, s)
		return
	}
	if s.vt == wasm.I64 {
		g.op(opI64Const, 0)
		return
	}
	g.op(opI32Const, 0)
}

// items returns the block items of a compound statement, without the
// declaration cc/v4 injects at the top of every function body,
// `static const char __func__[] = "name";` (parser.go:623); a use of
// __func__ is refused as a static local.
func items(cs *cc.CompoundStatement) []*cc.BlockItem {
	var r []*cc.BlockItem
	for l := cs.BlockItemList; l != nil; l = l.BlockItemList {
		if bi := l.BlockItem; !isFuncName(bi) {
			r = append(r, bi)
		}
	}
	return r
}

func isFuncName(bi *cc.BlockItem) bool {
	if bi.Case != cc.BlockItemDecl || bi.Declaration == nil {
		return false
	}
	il := bi.Declaration.InitDeclaratorList
	return il != nil && il.InitDeclaratorList == nil && il.InitDeclarator.Declarator.Name() == "__func__"
}

// localLabels records the names a `__label__ a, b;` declares (GCC manual,
// Local Labels). Labels are keyed by name for the whole function; the front
// end refuses a name declared or defined twice, so no two labels share a key.
// A statement expression may define the labels it declares.
func (g *fgen) localLabels(bi *cc.BlockItem) {
	if g.declared == nil {
		g.declared = map[string]bool{}
	}
	for l := bi.LabelDeclaration.IdentifierList; l != nil; l = l.IdentifierList {
		g.declared[l.Token2.SrcStr()] = true
	}
}

func (g *fgen) compound(cs *cc.CompoundStatement) error {
	depth := len(g.vlas)
	defer func() { g.endVLAScope(depth) }()
	for _, bi := range items(cs) {
		switch bi.Case {
		case cc.BlockItemLabel:
			g.localLabels(bi)
		case cc.BlockItemDecl:
			if err := g.localDeclaration(bi.Declaration); err != nil {
				return err
			}
		case cc.BlockItemStmt:
			if err := g.statement(bi.Statement); err != nil {
				return err
			}
		default:
			return unsupported(bi, "block item "+bi.Case.String())
		}
	}
	return nil
}

// condition evaluates e as a controlling expression: it pushes an i32
// that is non-zero when e compares unequal to 0 (C11 6.8.4.1).
func (g *fgen) condition(e cc.ExpressionNode) error {
	if isLD(e.Type()) {
		return g.ldCondition(e)
	}
	if isI128(e.Type()) {
		return g.iCondition(e)
	}
	if isCx(e.Type()) {
		return g.cxTruth(e)
	}
	if isLDCx(e.Type()) {
		return g.ldcxTruth(e)
	}
	from, err := g.rvalue(e)
	if err != nil {
		return err
	}
	switch {
	case from.isFloat:
		g.constF(0, from) // compares unequal to 0: true for NaN
		g.op(floatRel(opI32Ne, from))
	case from.vt == wasm.I64:
		g.op(opI64Eqz, opI32Eqz)
	}
	return nil
}

func (g *fgen) statement(s *cc.Statement) error {
	switch s.Case {
	case cc.StatementCompound:
		return g.compound(s.CompoundStatement)
	case cc.StatementExpr:
		if e := s.ExpressionStatement.ExpressionList; e != nil {
			return g.effect(e)
		}
		return nil
	case cc.StatementSelection:
		return g.selection(s.SelectionStatement)
	case cc.StatementIteration:
		return g.iteration(s.IterationStatement)
	case cc.StatementLabeled:
		return g.labeled(s.LabeledStatement)
	case cc.StatementJump:
		return g.jumpStatement(s.JumpStatement)
	case cc.StatementAsm:
		return g.asmStatement(s.AsmStatement)
	}
	return unsupported(s, "statement "+s.Case.String())
}

func (g *fgen) jumpStatement(j *cc.JumpStatement) error {
	switch j.Case {
	case cc.JumpStatementReturn:
		if e := j.ExpressionList; e != nil && (isLD(g.sig.rtype) || isI128(g.sig.rtype)) {
			// A long double or __int128 result goes to the caller's memory,
			// whose address is parameter 0.
			g.op(opLocalGet, 0)
			if err := g.quadAddr(e, g.sig.rtype); err != nil {
				return err
			}
			g.constant(quadSize, intScalar)
			g.op(0xfc, 10, 0, 0) // memory.copy
			g.ret()
			g.dead()
			return nil
		}
		if e := j.ExpressionList; e != nil && isAggregate(g.sig.rtype) && (isAggregate(e.Type()) || isCx(g.sig.rtype)) {
			// A structure or union result (BasicCABI.md): copied to the
			// caller's memory, whose address is parameter 0, or loaded as
			// a singleton's scalar.
			switch {
			case g.sig.sret != nil:
				g.op(opLocalGet, 0)
				if err := g.aggAddrAs(e, g.sig.rtype); err != nil {
					return err
				}
				g.constant(g.sig.sret.Size(), intScalar)
				g.op(0xfc, 10, 0, 0) // memory.copy
			case g.sig.result != nil:
				if err := g.aggAddr(e); err != nil {
					return err
				}
				op, align := g.result.load()
				g.memarg(op, align)
				g.epilogue()
				g.op(opReturn)
				g.cur.term = termReturn
				g.dead()
				return nil
			default:
				if err := g.effect(e); err != nil {
					return err
				}
			}
			g.ret()
			g.dead()
			return nil
		}
		if j.ExpressionList != nil {
			if g.void {
				if err := g.effect(j.ExpressionList); err != nil {
					return err
				}
			} else {
				if err := g.operand(j.ExpressionList, g.result); err != nil {
					return err
				}
				g.epilogue()
				g.op(opReturn)
				g.cur.term = termReturn
				g.dead()
				return nil
			}
		}
		// `return;` in a function with a result is allowed when the caller
		// does not use the value (C89 3.6.6.4); wasm needs one.
		g.ret()
		g.dead()
		return nil
	case cc.JumpStatementBreak:
		if len(g.breaks) == 0 {
			return unsupported(j, "break outside a loop or switch")
		}
		to := g.breaks[len(g.breaks)-1]
		g.restoreVLAs(g.scopeDepth[to])
		g.endJump(to)
		g.dead()
		return nil
	case cc.JumpStatementContinue:
		if len(g.continues) == 0 {
			return unsupported(j, "continue outside a loop")
		}
		to := g.continues[len(g.continues)-1]
		g.restoreVLAs(g.scopeDepth[to])
		g.endJump(to)
		g.dead()
		return nil
	case cc.JumpStatementGoto:
		// The graph takes the edge; structure() turns it into br, or
		// refuses a graph it makes irreducible.
		if err := g.gotoVLAs(j, j.Token2.SrcStr()); err != nil {
			return err
		}
		g.endJump(g.labelBlock(j.Token2.SrcStr()))
		g.dead()
		return nil
	case cc.JumpStatementGotoExpr:
		return g.gotoExpr(j)
	}
	return unsupported(j, "jump "+j.Case.String())
}

func (g *fgen) selection(s *cc.SelectionStatement) error {
	switch s.Case {
	case cc.SelectionStatementIf, cc.SelectionStatementIfElse:
		if err := g.condition(s.ExpressionList); err != nil {
			return err
		}
		then, join := g.newBlock(), g.newBlock()
		els := join
		if s.Case == cc.SelectionStatementIfElse {
			els = g.newBlock()
		}
		g.branch(then, els)
		g.cur = then
		if err := g.statement(s.Statement); err != nil {
			return err
		}
		g.endJump(join)
		if s.Case == cc.SelectionStatementIfElse {
			g.cur = els
			if err := g.statement(s.Statement2); err != nil {
				return err
			}
			g.endJump(join)
		}
		g.cur = join
		return nil
	case cc.SelectionStatementSwitch:
		return g.switchStatement(s)
	}
	return unsupported(s, "selection "+s.Case.String())
}

// switchStatement compiles a switch as a chain of comparisons of the
// promoted controlling value with each case value (C11 6.8.4.2), then the
// body, whose case labels are the chain's targets.
func (g *fgen) switchStatement(s *cc.SelectionStatement) error {
	st, ok := scalarOf(cc.IntegerPromotion(s.ExpressionList.Type()))
	if !ok {
		return unsupported(s, "switch on "+typeName(s.ExpressionList.Type()))
	}
	from, err := g.rvalue(s.ExpressionList)
	if err != nil {
		return err
	}
	g.convert(from, st)
	tmp := g.local(st.vt)
	g.op(opLocalSet)
	g.uleb(uint64(tmp))
	exit := g.newBlock()
	target := exit
	var spans []caseSpan
	for _, l := range s.LabeledStatements() {
		if l.Case == cc.LabeledStatementLabel {
			continue // a goto target inside the switch, not a case
		}
		b := g.newBlock()
		g.cases[l] = b
		switch l.Case {
		case cc.LabeledStatementDefault:
			target = b
			continue
		}
		// case V: and case LO ... HI: (GCC manual, Case Ranges), the values
		// converted to the promoted type of the controlling expression, as
		// clang does.
		v, ok := intValue(l.ConstantExpression)
		if !ok {
			return unsupported(l, "non-constant case")
		}
		lo := convertConst(v, st)
		hi := lo
		if l.Case == cc.LabeledStatementRange {
			// The front end refuses a bound that is not constant ("cannot
			// evaluate constant expression"); intValue still refuses one it
			// folded from an address, as clang does.
			if v, ok = intValue(l.ConstantExpression2); !ok {
				return unsupported(l, "non-constant case")
			}
			hi = convertConst(v, st)
		}
		if above(lo, hi, st) {
			continue // an empty range matches nothing (GCC and clang warn)
		}
		spans = append(spans, caseSpan{lo, hi, l})
		g.op(opLocalGet)
		g.uleb(uint64(tmp))
		eq := byte(opI32Eq)
		if lo != hi {
			// LO <= V <= HI as V - LO <= HI - LO, unsigned: no table, so
			// 0 ... 0xffffffff costs the same as 1 ... 2.
			g.constant(lo, st)
			g.op(opFor(opI32Sub, st))
			g.constant(int64(uint64(hi)-uint64(lo)), st)
			eq = opI32LeU
		} else {
			g.constant(lo, st)
		}
		if st.vt == wasm.I64 {
			eq += i64CompareDelta
		}
		g.op(eq)
		next := g.newBlock()
		g.branch(b, next)
		g.cur = next
	}
	if err := overlapping(spans, st); err != nil {
		return err
	}
	g.endJump(target)
	g.dead()
	g.breaks = append(g.breaks, exit)
	g.markDepth(exit)
	err = g.statement(s.Statement)
	g.breaks = g.breaks[:len(g.breaks)-1]
	if err != nil {
		return err
	}
	g.jump(exit)
	return nil
}

// labelBlock returns the block a label names: labels have function scope
// (C11 6.2.1p3), and a goto may come before its label.
func (g *fgen) labelBlock(name string) *block {
	b, ok := g.labels[name]
	if !ok {
		b = g.newBlock()
		g.labels[name] = b
	}
	return b
}

func (g *fgen) labeled(l *cc.LabeledStatement) error {
	if l.Case == cc.LabeledStatementLabel {
		g.jump(g.labelBlock(l.Token.SrcStr()))
		return g.statement(l.Statement)
	}
	b, ok := g.cases[l]
	if !ok {
		return unsupported(l, "case label outside a switch")
	}
	g.jump(b) // falling through from the previous case
	return g.statement(l.Statement)
}

func (g *fgen) iteration(s *cc.IterationStatement) error {
	switch s.Case {
	case cc.IterationStatementWhile:
		head, body, exit := g.newBlock(), g.newBlock(), g.newBlock()
		g.jump(head)
		if err := g.condition(s.ExpressionList); err != nil {
			return err
		}
		g.branch(body, exit)
		g.cur = body
		if err := g.loopBody(s.Statement, exit, head); err != nil {
			return err
		}
		g.endJump(head)
		g.cur = exit
		return nil
	case cc.IterationStatementDo:
		body, test, exit := g.newBlock(), g.newBlock(), g.newBlock()
		g.jump(body)
		if err := g.loopBody(s.Statement, exit, test); err != nil {
			return err
		}
		g.jump(test)
		if err := g.condition(s.ExpressionList); err != nil {
			return err
		}
		g.branch(body, exit)
		g.cur = exit
		return nil
	case cc.IterationStatementFor, cc.IterationStatementForDecl:
		if s.Case == cc.IterationStatementForDecl {
			depth := len(g.vlas)
			if err := g.localDeclaration(s.Declaration); err != nil {
				return err
			}
			if len(g.vlas) != depth {
				return unsupported(s.Declaration, "variable-length array in a for declaration")
			}
		} else if s.ExpressionList != nil {
			if err := g.effect(s.ExpressionList); err != nil {
				return err
			}
		}
		cond, step := s.ExpressionList2, s.ExpressionList3
		if s.Case == cc.IterationStatementForDecl {
			cond, step = s.ExpressionList, s.ExpressionList2
		}
		head, body, next, exit := g.newBlock(), g.newBlock(), g.newBlock(), g.newBlock()
		g.jump(head)
		if cond != nil {
			if err := g.condition(cond); err != nil {
				return err
			}
			g.branch(body, exit)
		} else {
			g.endJump(body)
		}
		g.cur = body
		if err := g.loopBody(s.Statement, exit, next); err != nil {
			return err
		}
		g.jump(next)
		if step != nil {
			if err := g.effect(step); err != nil {
				return err
			}
		}
		g.endJump(head)
		g.cur = exit
		return nil
	}
	return unsupported(s, "iteration "+s.Case.String())
}

func (g *fgen) loopBody(s *cc.Statement, brk, cont *block) error {
	g.breaks = append(g.breaks, brk)
	g.continues = append(g.continues, cont)
	g.markDepth(brk)
	g.markDepth(cont)
	err := g.statement(s)
	g.breaks = g.breaks[:len(g.breaks)-1]
	g.continues = g.continues[:len(g.continues)-1]
	return err
}

// localDeclaration gives each block-scope integer object a wasm local.
func (g *fgen) localDeclaration(decl *cc.Declaration) error {
	if decl.Case != cc.DeclarationDecl {
		return nil
	}
	for il := decl.InitDeclaratorList; il != nil; il = il.InitDeclaratorList {
		id := il.InitDeclarator
		d := id.Declarator
		switch {
		case d.IsTypename() && hasVLA(d.Type()):
			// Its size is a run-time value, which cc/v4 folds into
			// constants wherever sizeof meets it (20040423-1.c).
			return unsupported(d, "variable-length type")
		case d.IsTypename(), d.Type().Kind() == cc.Function, d.IsExtern():
			continue
		case d.IsStatic():
			// Initialised once, before the program starts (C11 6.2.4p3,
			// 6.7.9p10): not here.
			if err := g.m.staticLocal(g.name, d, id); err != nil {
				return err
			}
			continue
		}
		if pointsToVLA(d.Type()) {
			// Its size expressions would have to be evaluated here, and
			// its element size kept (vla.go).
			return unsupported(d, "pointer to a variable-length array that is not a parameter's")
		}
		s, ok := scalarOf(d.Type())
		if !ok || d.AddressTaken() {
			if err := g.memoryLocal(d, id); err != nil {
				return err
			}
			continue
		}
		idx, ok := g.vars[d]
		if !ok {
			idx = g.local(s.vt)
			g.vars[d] = idx
		}
		if id.Case != cc.InitDeclaratorInit {
			continue
		}
		if id.Initializer.AssignmentExpression == nil {
			return unsupported(id.Initializer, "braced initializer")
		}
		if err := g.operand(id.Initializer.AssignmentExpression, s); err != nil {
			return err
		}
		g.op(opLocalSet)
		g.uleb(uint64(idx))
	}
	return nil
}
