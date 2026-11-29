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
	v, _ := intValue(x) // internal/cc folded the call to 0 or 1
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
	if folds(a) {
		return 1
	}
	return 0
}

// folds reports whether clang's front end folds a, of arithmetic type, to a
// constant where cc/v4 does not (see constantP): a call of an impure builtin
// whose result is constant.
func folds(a cc.ExpressionNode) bool {
	if a.Pure() && a.Value() != cc.Unknown {
		return true
	}
	if x, ok := strip(a).(*cc.CastExpression); ok && x.Case == cc.CastExpressionCast {
		return folds(x.CastExpression)
	}
	switch name, args := callOf(a); {
	case name == "__builtin_expect" && len(args) == 2:
		return folds(args[0])
	case isFloatConstantBuiltin(name):
		return len(args) == 0 || len(args) == 1 && isStringLiteral(args[0])
	}
	return false
}

// callOf returns the name and the arguments of the call e of a function; the
// name is empty when e is not one.
func callOf(e cc.ExpressionNode) (string, []cc.ExpressionNode) {
	x, ok := strip(e).(*cc.PostfixExpression)
	if !ok || x.Case != cc.PostfixExpressionCall {
		return "", nil
	}
	name := "" // a call through a pointer has no name
	if d := functionDesignator(x.PostfixExpression); d != nil {
		name = d.Name()
	}
	var args []cc.ExpressionNode
	for l := x.ArgumentExpressionList; l != nil; l = l.ArgumentExpressionList {
		args = append(args, l.AssignmentExpression)
	}
	return name, args
}

// constantInt is intValue, seeing through __builtin_expect of a constant.
func constantInt(e cc.ExpressionNode) (int64, bool) {
	if name, args := callOf(e); name == "__builtin_expect" && len(args) == 2 {
		return constantInt(args[0])
	}
	return intValue(e)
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

// isStringLiteral reports whether e is a string literal, cast or not.
func isStringLiteral(e cc.ExpressionNode) bool {
	e = strip(e)
	if c, ok := e.(*cc.CastExpression); ok && c.Case == cc.CastExpressionCast {
		return isStringLiteral(c.CastExpression)
	}
	p, ok := e.(*cc.PrimaryExpression)
	if !ok {
		return false
	}
	_, str := p.Value().(cc.StringValue)
	return str
}

// pointerConstant reports whether the pointer a is a constant that clang
// folds at -O0: an integer constant cast to a pointer, or a string literal
// plus or minus a zero.
func pointerConstant(a cc.ExpressionNode) bool {
	switch x := strip(a).(type) {
	case *cc.CastExpression:
		if x.Case == cc.CastExpressionCast {
			if t := x.CastExpression.Type(); t != nil && cc.IsArithmeticType(t) {
				return folds(x.CastExpression)
			}
			return pointerConstant(x.CastExpression)
		}
	case *cc.AdditiveExpression:
		if x.Case == cc.AdditiveExpressionAdd || x.Case == cc.AdditiveExpressionSub {
			if n, ok := constantInt(x.MultiplicativeExpression); ok && n == 0 {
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
// that is its value. cc/v4 has refused any call that does not have three
// operands, the first an integer constant expression.
func chooseOperand(x *cc.PostfixExpression) cc.ExpressionNode {
	var args []cc.ExpressionNode
	for l := x.ArgumentExpressionList; l != nil; l = l.ArgumentExpressionList {
		args = append(args, l.AssignmentExpression)
	}
	if v, _ := intValue(args[0]); v != 0 {
		return args[1]
	}
	return args[2]
}

// chosen replaces a call of __builtin_choose_expr by its value operand, so
// that it can be an lvalue or an aggregate; any other expression is returned
// as it is.
func chosen(x *cc.PostfixExpression) cc.ExpressionNode {
	if x.Case == cc.PostfixExpressionCall {
		if d := functionDesignator(x.PostfixExpression); d != nil && d.Name() == "__builtin_choose_expr" {
			return chooseOperand(x)
		}
	}
	return x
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
