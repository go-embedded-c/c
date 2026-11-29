package wasmgen

import (
	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/wasm"
)

// __builtin_constant_p, __builtin_choose_expr, __builtin_types_compatible_p,
// __builtin_bcopy and __builtin_clrsb (GCC manual, "Other Builtins" and "Bit
// Operation Builtins"), each what clang 23.1.4 emits for wasm32 at -O0.

// folded pushes the integer cc/v4 folded the call x to.
func (g *fgen) folded(x *cc.PostfixExpression, name string) error {
	v, ok := intValue(x)
	if !ok {
		return unsupported(x, name+" that was not folded to a constant")
	}
	g.constant(v, intScalar)
	return g.builtinResult(x, intScalar)
}

// constantP is __builtin_constant_p(a) as clang folds it at -O0, where the
// front end decides and the optimiser, which the GCC manual's wording is
// about, does not run: 1 when a folds to a constant without side effects, and
// for a pointer when it is a null constant or a string literal (at offset 0,
// or cast: clang does not fold "hi" + 1); 0 otherwise, an address of an object included. The argument is
// not evaluated.
//
// What clang's front end evaluates beyond what cc/v4 folds is in the patched
// internal/cc for a pure operand (a const object with a constant initializer,
// a character of a string literal, the difference of two pointers into one
// object); here is __builtin_inf and __builtin_nan of a constant and
// __builtin_expect of constants.
func constantP(a cc.ExpressionNode) int64 {
	t := a.Type()
	switch {
	case t == nil:
		return 0
	case isAggregate(t):
		return 0
	case t.Kind() == cc.Ptr || t.Kind() == cc.Array || t.Kind() == cc.Function:
		if pointerConstant(a) {
			return 1
		}
		return 0
	}
	if a.Pure() && a.Value() != cc.Unknown {
		return 1
	}
	if folds(a, 0) {
		return 1
	}
	return 0
}

// folds reports whether clang's front end folds a, of arithmetic type, to a
// constant where cc/v4 does not (see constantP): a call of an impure builtin
// whose result is constant.
func folds(a cc.ExpressionNode, depth int) bool {
	if depth > 8 {
		return false
	}
	if a.Pure() && a.Value() != cc.Unknown {
		return true
	}
	switch x := strip(a).(type) {
	case *cc.CastExpression:
		if x.Case == cc.CastExpressionCast {
			return folds(x.CastExpression, depth+1)
		}
	case *cc.PostfixExpression:
		if x.Case != cc.PostfixExpressionCall {
			break
		}
		d := functionDesignator(x.PostfixExpression)
		if d == nil {
			break
		}
		var args []cc.ExpressionNode
		for l := x.ArgumentExpressionList; l != nil; l = l.ArgumentExpressionList {
			args = append(args, l.AssignmentExpression)
		}
		switch name := d.Name(); {
		case name == "__builtin_expect" && len(args) == 2:
			return folds(args[0], depth+1)
		case isFloatConstantBuiltin(name):
			if len(args) == 0 {
				return true
			}
			if len(args) == 1 {
				return isStringLiteral(args[0])
			}
		}
	}
	return false
}

// isFloatConstantBuiltin reports whether name is __builtin_inf, huge_val or
// nan of a type.
func isFloatConstantBuiltin(name string) bool {
	switch name {
	case "__builtin_inf", "__builtin_inff", "__builtin_infl",
		"__builtin_huge_val", "__builtin_huge_valf", "__builtin_huge_vall",
		"__builtin_nan", "__builtin_nanf", "__builtin_nanl",
		"__builtin_nans", "__builtin_nansf", "__builtin_nansl":
		return true
	}
	return false
}

// isStringLiteral reports whether e is a string literal.
func isStringLiteral(e cc.ExpressionNode) bool {
	p, ok := strip(e).(*cc.PrimaryExpression)
	if !ok {
		return false
	}
	_, str := p.Value().(cc.StringValue)
	return str
}

// pointerConstant reports whether the pointer a is a null pointer constant
// or a string literal plus or minus an integer constant.
func pointerConstant(a cc.ExpressionNode) bool {
	if _, ok := intValue(a); ok {
		return true
	}
	switch x := strip(a).(type) {
	case *cc.CastExpression:
		if x.Case == cc.CastExpressionCast {
			return pointerConstant(x.CastExpression)
		}
	case *cc.AdditiveExpression:
		if x.Case == cc.AdditiveExpressionAdd || x.Case == cc.AdditiveExpressionSub {
			if n, ok := intValue(x.MultiplicativeExpression); ok && n == 0 {
				return isStringLiteral(x.AdditiveExpression)
			}
		}
	case *cc.PrimaryExpression:
		_, ok := x.Value().(cc.StringValue)
		return ok
	}
	return false
}

// chooseOperand returns the operand of the call x of __builtin_choose_expr
// that is its value; ok is false when the first operand is not an integer
// constant (cc/v4 refuses that already; this is the guard for a call that
// reaches here some other way).
func chooseOperand(x *cc.PostfixExpression) (cc.ExpressionNode, bool) {
	var args []cc.ExpressionNode
	for l := x.ArgumentExpressionList; l != nil; l = l.ArgumentExpressionList {
		args = append(args, l.AssignmentExpression)
	}
	if len(args) != 3 {
		return nil, false
	}
	v, ok := intValue(args[0])
	if !ok {
		return nil, false
	}
	if v != 0 {
		return args[1], true
	}
	return args[2], true
}

// chosen replaces a call of __builtin_choose_expr by its value operand, so
// that it can be an lvalue or an aggregate; any other expression is returned
// as it is.
func chosen(e cc.ExpressionNode) cc.ExpressionNode {
	x, ok := e.(*cc.PostfixExpression)
	if !ok || x.Case != cc.PostfixExpressionCall {
		return e
	}
	d := functionDesignator(x.PostfixExpression)
	if d == nil || d.Name() != "__builtin_choose_expr" {
		return e
	}
	if c, ok := chooseOperand(x); ok {
		return c
	}
	return e
}

// bcopy compiles __builtin_bcopy(src, dst, n): the arguments in order, then
// memory.copy of n bytes from src to dst when n is not 0, as clang does (a
// bulk copy of 0 bytes past the end of memory traps, memmove's does not).
func (g *fgen) bcopy(x *cc.PostfixExpression, args []cc.ExpressionNode) error {
	var l [3]uint32
	for i, a := range args {
		from, err := g.rvalue(a)
		if err != nil {
			return err
		}
		if from.isFloat {
			return unsupported(x, "__builtin_bcopy of a floating argument")
		}
		g.convert(from, u32)
		l[i] = g.local(wasm.I32)
		g.setLocal(l[i])
	}
	g.getLocal(l[2])
	g.op(opIf, 0x40)
	g.getLocal(l[1])
	g.getLocal(l[0])
	g.getLocal(l[2])
	g.op(0xfc, 10, 0, 0) // memory.copy
	g.op(opEnd)
	return g.builtinResult(x, scalar{})
}

// clrsb compiles __builtin_clrsb, clrsbl and clrsbll: the number of leading
// redundant sign bits of the argument, clz(x < 0 ? ~x : x) - 1, in the
// argument's width, int and long being 32 bits and long long 64 (GCC manual,
// "Bit Operation Builtins").
func (g *fgen) clrsb(x *cc.PostfixExpression, b string, a cc.ExpressionNode) error {
	from, err := g.rvalue(a)
	if err != nil {
		return err
	}
	if from.isFloat || from.ptr {
		return unsupported(x, "__builtin_"+b+" of "+typeName(a.Type()))
	}
	s := intScalar
	if b == "clrsbll" {
		s = s64
	}
	g.convert(from, s)
	v := g.local(s.vt)
	g.setLocal(v)
	g.getLocal(v)
	g.constant(-1, s)
	g.op(opFor(opI32Xor, s))
	g.getLocal(v)
	g.getLocal(v)
	g.zero(s)
	lt := byte(opI32LtS)
	if s.vt == wasm.I64 {
		lt += i64CompareDelta
	}
	g.op(lt, opSelect)
	if s.vt == wasm.I64 {
		g.op(opI64Clz)
		g.constant(1, s64)
		g.op(opI64Sub, opI32WrapI64)
	} else {
		g.op(opI32Clz)
		g.constant(1, intScalar)
		g.op(opI32Sub)
	}
	return g.builtinResult(x, intScalar)
}
