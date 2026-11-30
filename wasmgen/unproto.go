package wasmgen

import (
	"strings"

	"github.com/go-embedded-c/c/internal/cc"
)

// Calls without a prototype (C17 6.5.2.2p6): the arguments undergo the
// default argument promotions, and a call whose argument count or types
// differ from the function's definition is undefined. wasm types every
// function, so clang lowers the call with the signature of its arguments
// (WebAssemblyAddMissingPrototypes.cpp gives an undefined callee that
// signature; an indirect call carries it in call_indirect, and traps when the
// pointee's differs), and a call of a function defined here with other
// arguments goes through a wrapper that drops the extra arguments and gives
// the missing ones the null value (WebAssemblyFixFunctionBitcasts.cpp,
// createWrapper). Probed with clang 23.1.4: gcc torture pr67037.c,
// va-arg-2.c, 920501-1.c.

// promotedParam returns the parameter an argument is passed as after the
// default argument promotions: an integer of rank below int as an int, a
// float as a double, an array as the pointer it decays to.
func promotedParam(a cc.ExpressionNode) (param, bool) {
	t := a.Type()
	if t.Kind() == cc.Array || designatesArray(a) {
		t = t.Decay()
	}
	if cc.IsIntegerType(t) {
		t = cc.IntegerPromotion(t)
	}
	pass, s, ok := abiOf(t)
	if !ok {
		return param{}, false
	}
	if pass == passDirect && s.isFloat && !isAggregate(t) {
		s = f64Scalar // float is promoted to double
	}
	return param{pass, s, t}, true
}

// argumentSig is base, the declared result, with the promoted arguments as
// its parameters.
func argumentSig(n cc.Node, base sig, args []cc.ExpressionNode) (sig, error) {
	sg := base
	sg.params = make([]param, 0, len(args))
	for _, a := range args {
		p, ok := promotedParam(a)
		if !ok {
			return sig{}, unsupported(n, "argument of type "+typeName(a.Type())+" in a call without a prototype")
		}
		sg.params = append(sg.params, p)
	}
	return sg, nil
}

// unprototypedImport returns the import of a function declared without a
// prototype, f(), that this unit calls with arguments and does not define:
// its signature is the call's. Every call must give it the same one; nil when
// the callee is not of that kind.
func (g *fgen) unprototypedImport(x *cc.PostfixExpression, d *cc.Declarator, args []cc.ExpressionNode) (*funcSym, error) {
	ft, ok := d.Type().(*cc.FunctionType)
	name := d.Name()
	if !ok || !unprototyped(ft) || len(args) == 0 || d.Position().Filename == "<builtin>" || strings.HasPrefix(name, "__builtin_") {
		return nil, nil
	}
	if _, ok := libc[name]; ok {
		return nil, nil
	}
	if t, err := g.m.aliasTarget(name); t != nil || err != nil {
		return nil, err
	}
	f := g.m.funcs[name]
	if f != nil && f.defined {
		return nil, nil
	}
	base, err := signature(x, ft)
	if err != nil {
		return nil, err
	}
	sg, err := argumentSig(x, base, args)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return g.m.importFunc(name, sg), nil
	}
	if g.m.wasmType(f.sig) != g.m.wasmType(sg) {
		return nil, unsupported(x, "calls of a function declared without a prototype with different arguments")
	}
	return f, nil
}

// fitArguments adapts the arguments of a call of a defined function to its
// parameters, as clang's wrapper does: the first len(params) arguments are
// kept, the others are returned to be evaluated for their effects, and fill
// trailing parameters get zero. The arguments kept must have the wasm type of
// their parameter, and the parameters zero-filled must be scalars; any other
// call is refused. It never reads an argument that is not there.
func fitArguments(n cc.Node, sg *sig, args []cc.ExpressionNode) (kept, extra []cc.ExpressionNode, fill int, err error) {
	k := min(len(args), len(sg.params))
	refuse := func() ([]cc.ExpressionNode, []cc.ExpressionNode, int, error) {
		return nil, nil, 0, unsupported(n, "call whose arguments do not fit the parameters of a function defined here")
	}
	for i := range k {
		p, ok := promotedParam(args[i])
		q := sg.params[i]
		if !ok || p.pass != passDirect || q.pass != passDirect || p.s.vt != q.s.vt {
			return refuse()
		}
	}
	for _, q := range sg.params[k:] {
		if q.pass != passDirect {
			return refuse()
		}
	}
	return args[:k], args[k:], len(sg.params) - k, nil
}
