// Package wasmgen compiles a checked C translation unit to a relocatable
// wasm32 object (tool-conventions Linking.md), which wasm-ld links with
// wasi-libc. The design and its order of work are in docs/design-m2.md.
//
// Increment W2: functions with integer parameters and results, integer
// locals, integer globals (initialised, tentative, static, extern), integer
// expressions, direct calls to functions defined here or elsewhere, and
// return. Control flow other than return comes with W3, memory with W4.
// Anything else is refused with an *Unsupported error that names the
// construct, so a corpus run counts refusals by cause.
package wasmgen

import (
	"fmt"
	"strings"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/wasm"
)

// Unsupported is a construct the generator does not compile yet.
type Unsupported struct {
	Pos  string // file:line:col
	What string // the construct, a stable label for counting
}

func (e *Unsupported) Error() string { return fmt.Sprintf("%s: not supported yet: %s", e.Pos, e.What) }

func unsupported(n cc.Node, what string) error {
	return &Unsupported{Pos: n.Position().String(), What: what}
}

// Limits bound the work of one compilation; the AST may come from an
// untrusted notebook cell.
type Limits struct {
	MaxFunctionBytes int // the largest function body (1 MiB when zero)
	MaxDepth         int // the deepest expression nesting (1000 when zero)
	// MaxModuleBytes bounds the function bodies and the data segments,
	// alignment padding included, of the whole object: 256 MiB when zero,
	// at most maxModuleBytes.
	MaxModuleBytes int
}

// maxModuleBytes keeps every offset of the object, which the wasm object
// format and Encode hold in 32 bits, far from wrapping, and every data offset
// a valid i32.const. It fits int on 32-bit platforms too.
const maxModuleBytes = 1<<31 - 1

func (l Limits) withDefaults() Limits {
	if l.MaxFunctionBytes == 0 {
		l.MaxFunctionBytes = 1 << 20
	}
	if l.MaxModuleBytes == 0 {
		l.MaxModuleBytes = 256 << 20
	}
	l.MaxModuleBytes = min(l.MaxModuleBytes, maxModuleBytes)
	if l.MaxDepth == 0 {
		l.MaxDepth = 1000
	}
	return l
}

// module is the object being built.
type module struct {
	o     *wasm.Object
	lim   Limits
	types map[string]uint32 // signature -> type index

	// Function symbols by name. A defined function has its position in
	// o.Funcs; an undefined one its position in o.Imports.
	funcs map[string]*funcSym
	// The alias declarations by name, and the file-scope definitions by
	// name (alias.go).
	aliases map[string]aliasDecl
	defs    map[string]*cc.Declarator
	// Data symbols by name (file scope objects).
	data map[string]*dataSym
	// Static locals by declarator, and the names their symbols took.
	locals     map[*cc.Declarator]*dataSym
	localNames map[string]bool
	// Label addresses (labeladdr.go): the value of &&label, by function and
	// label, and the labels whose address each function takes, in order.
	fn string // the function being compiled
	// The __func__ of each function, which items leaves out: defined on use.
	funcNames   map[*cc.Declarator]*cc.InitDeclarator
	labelIDs    map[labelKey]int64
	takenLabels map[string][]string
	// File-scope compound literals.
	complits map[*cc.PostfixExpression]*dataSym
	// String literal symbols by contents.
	strings map[string]uint32
	sp      uint32 // the __stack_pointer symbol, when imported
	tbl     uint32 // the __indirect_function_table symbol, when imported

	calls []callSite

	// The bytes of the object so far, against MaxModuleBytes (room): the
	// function bodies, and dataEnd, where the next data segment may start.
	used, dataEnd int64

	// The first compiler-rt name the generated code calls that this unit
	// declares with another wasm type (libFunc).
	libClash string
}

type funcSym struct {
	sym     uint32 // symbol index
	defined bool
	pos     int // in o.Funcs or o.Imports
	sig
}

// sig is a C signature as BasicCABI.md lowers it to wasm: each parameter
// passed directly, through a pointer, or not at all; the result returned
// directly, or through a pointer the caller passes first (sret).
type sig struct {
	params []param
	result *scalar // the direct result, nil for none
	sret   cc.Type // the aggregate returned through a pointer, or nil
	rtype  cc.Type // the C result type
	// variadic: the arguments after params are stored in a buffer whose
	// address is the last wasm parameter (BasicCABI.md, varargs).
	variadic bool
}

type param struct {
	pass passing
	s    scalar // the wasm value: the scalar, or the pointer
	t    cc.Type
}

// signature returns the lowering of ft.
func signature(n cc.Node, ft *cc.FunctionType) (sig, error) {
	var sg sig
	for _, p := range params(ft) {
		pass, s, ok := abiOf(p.Type())
		if !ok {
			return sig{}, unsupported(n, "parameter of type "+typeName(p.Type()))
		}
		sg.params = append(sg.params, param{pass, s, p.Type()})
	}
	r := ft.Result()
	sg.rtype = r
	sg.variadic = ft.IsVariadic()
	if isVoid(r) {
		return sg, nil
	}
	pass, s, ok := abiOf(r)
	switch {
	case !ok:
		return sig{}, unsupported(n, "result of type "+typeName(r))
	case pass == passIndirect, pass == passQuad:
		sg.sret = r
	case pass == passDirect:
		sg.result = &s
	}
	return sg, nil
}

// scalarSig is the signature of a function of scalars (the library ones).
func scalarSig(ps []scalar, r *scalar) sig {
	var sg sig
	for _, s := range ps {
		sg.params = append(sg.params, param{pass: passDirect, s: s})
	}
	sg.result = r
	return sg
}

// wasmType returns the function type of a signature, sharing type indices.
func (m *module) wasmType(sg sig) uint32 {
	var t wasm.FuncType
	if sg.sret != nil {
		t.Params = append(t.Params, wasm.I32)
	}
	for _, p := range sg.params {
		switch p.pass {
		case passIgnored:
		case passQuad:
			t.Params = append(t.Params, wasm.I64, wasm.I64)
		default:
			t.Params = append(t.Params, p.s.vt)
		}
	}
	if sg.variadic {
		t.Params = append(t.Params, wasm.I32)
	}
	r := sg.result
	if r != nil {
		t.Results = []wasm.ValType{r.vt}
	}
	key := fmt.Sprint(t.Params, t.Results)
	if i, ok := m.types[key]; ok {
		return i
	}
	m.o.Types = append(m.o.Types, t)
	m.types[key] = uint32(len(m.o.Types) - 1)
	return m.types[key]
}

type dataSym struct {
	sym     uint32
	defined bool
	seg     int // segment index when defined
}

// callSite is a call immediate to patch once the function indices are
// known: the imports come first in the index space, and they are
// discovered while compiling the bodies.
type callSite struct {
	fn     int // in o.Funcs
	offset uint32
	callee *funcSym
}

// Compile compiles the external declarations of ast that come from the file
// named file; the predefined and builtin sources, and headers, only declare.
func Compile(ast *cc.AST, file string) ([]byte, error) {
	return CompileLimits(ast, file, Limits{})
}

// InternalError is a panic inside the generator or in a cc/v4 helper it
// called, recovered: the AST may come from untrusted text, and a defect
// must not take the process down. Unlike *Unsupported, it is a bug.
type InternalError struct {
	Value any
}

func (e *InternalError) Error() string { return fmt.Sprintf("wasmgen: internal error: %v", e.Value) }

// CompileLimits is Compile with explicit limits.
func CompileLimits(ast *cc.AST, file string, lim Limits) (obj []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			obj, err = nil, &InternalError{Value: r}
		}
	}()
	m := &module{o: &wasm.Object{}, lim: lim.withDefaults(), types: map[string]uint32{}, funcs: map[string]*funcSym{}, data: map[string]*dataSym{}, strings: map[string]uint32{},
		locals: map[*cc.Declarator]*dataSym{}, localNames: map[string]bool{},
		complits: map[*cc.PostfixExpression]*dataSym{}}
	var defs []*cc.FunctionDefinition
	for l := ast.TranslationUnit; l != nil; l = l.TranslationUnit {
		ed := l.ExternalDeclaration
		if !fromUnit(ed.Position().Filename, file) {
			continue
		}
		switch ed.Case {
		case cc.ExternalDeclarationFuncDef:
			m.noteAlias(ed.FunctionDefinition.Declarator)
			m.noteDefinition(ed.FunctionDefinition.Declarator)
			if err := m.declareFunction(ed.FunctionDefinition); err != nil {
				return nil, err
			}
			defs = append(defs, ed.FunctionDefinition)
		case cc.ExternalDeclarationDecl:
			if err := m.declaration(ed.Declaration); err != nil {
				return nil, err
			}
		default:
			return nil, unsupported(ed, "file-scope "+ed.Case.String())
		}
	}
	if err := m.checkAliases(); err != nil {
		return nil, err
	}
	for _, fd := range defs {
		if err := m.function(fd); err != nil {
			return nil, err
		}
	}
	if err := m.checkLibClash(); err != nil {
		return nil, err
	}
	// room checked each body and segment before it was built; the padding
	// that aligns a segment is known only once it is placed.
	if m.used > int64(m.lim.MaxModuleBytes) {
		return nil, &Unsupported{Pos: file, What: moduleTooLarge}
	}
	m.finish()
	return m.o.Encode(), nil
}

// fromUnit reports whether a declaration at a position in name belongs to
// the unit being compiled: the predefined and builtin sources and the
// headers only declare. The name is not always file: a #line directive
// renames the rest of the source (gcc torture 20010206-1.c).
func fromUnit(name, file string) bool {
	if name == file {
		return true
	}
	return !strings.HasPrefix(name, "<") && !strings.HasSuffix(name, ".h")
}

// params returns the parameters of ft; cc/v4 gives `(void)` one parameter
// of type void.
func params(ft *cc.FunctionType) []*cc.Parameter {
	ps := ft.Parameters()
	if len(ps) == 1 && isVoid(ps[0].Type()) {
		return nil
	}
	return ps
}

func (m *module) symbol(s wasm.Symbol) uint32 {
	m.o.Symbols = append(m.o.Symbols, s)
	return uint32(len(m.o.Symbols) - 1)
}

func linkFlags(d *cc.Declarator) uint32 {
	if d.Linkage() == cc.Internal {
		return wasm.SymBindingLocal
	}
	return wasm.SymHidden // clang's default visibility for a static link
}

// checkMain refuses the main clang refuses at compile time, with its
// diagnostics (probed: clang 23.1.4): the first parameter is an int, the
// second and third a char **, and there are at most three.
func checkMain(d *cc.Declarator, ft *cc.FunctionType) error {
	ps := params(ft)
	if len(ps) > 3 {
		return unsupported(d, "too many parameters to 'main': must be 0 or 3 or fewer")
	}
	isCharPP := func(t cc.Type) bool {
		p, ok := t.(*cc.PointerType)
		if !ok {
			return false
		}
		q, ok := p.Elem().(*cc.PointerType)
		return ok && q.Elem().Kind() == cc.Char
	}
	what := []string{"first parameter of 'main' (argument count) must be of type 'int'", "second parameter of 'main' (argument vector) must be of type 'char **'", "third parameter of 'main' (environment) must be of type 'char **'"}
	for i, p := range ps {
		t := p.Type()
		if i == 0 && t.Kind() != cc.Int || i > 0 && !isCharPP(t) {
			return unsupported(d, what[i])
		}
	}
	return nil
}

// declareFunction gives a definition its place and symbol before any body
// is compiled, so calls may come before the definition.
func (m *module) declareFunction(fd *cc.FunctionDefinition) error {
	d := fd.Declarator
	ft, ok := d.Type().(*cc.FunctionType)
	if !ok {
		// cc/v4 accepts `A{}` as a definition of A with the type int.
		return unsupported(d, "function definition of type "+typeName(d.Type()))
	}
	sg, err := signature(d, ft)
	if err != nil {
		return err
	}
	if fd.DeclarationList != nil {
		sg = knrPromote(sg)
	}
	name := d.Name()
	if f := m.funcs[name]; f != nil && f.defined {
		return unsupported(d, "function defined twice")
	}
	if name == "main" {
		if err := checkMain(d, ft); err != nil {
			return err
		}
	}
	symName := name
	if name == "main" && len(sg.params) == 2 && !sg.variadic && sg.params[0].s.vt == wasm.I32 && !sg.params[0].s.ptr && sg.params[1].s.ptr {
		// int main(int argc, char *argv[]) is the symbol __main_argc_argv
		// (BasicCABI.md, "User entrypoint"), and clang emits no `main`:
		// wasi-libc's __main_void calls it with the arguments.
		//
		// Any other main that takes parameters, main(int) or main(int,
		// char **, char **), stays a plain `main` as clang emits it (probed:
		// .functype main (i32, i32, i32)). Nothing calls it: crt1's
		// __main_void calls __main_argc_argv, which no one defines, and
		// wasm-ld makes that an `unreachable` stub, so the program traps as
		// clang's does (gcc torture alias-4.c, main (int argc)).
		symName = "__main_argc_argv"
	}
	m.o.Funcs = append(m.o.Funcs, wasm.Func{Type: m.wasmType(sg)})
	f := &funcSym{defined: true, pos: len(m.o.Funcs) - 1, sig: sg}
	f.sym = m.symbol(wasm.Symbol{Kind: wasm.SymFunction, Flags: linkFlags(d), Name: symName})
	m.funcs[name] = f
	if symName == "main" && len(sg.params) == 0 && !sg.variadic {
		// wasi-libc's crt1.o calls __main_void for a main that takes no
		// arguments; clang defines it on the same function.
		alias := *f
		alias.sym = m.symbol(wasm.Symbol{Kind: wasm.SymFunction, Flags: wasm.SymHidden, Name: "__main_void"})
		m.funcs["__main_void"] = &alias
	}
	return nil
}

// callee returns the symbol for a call of name, declared by d, importing
// it when it is not defined in this unit.
func (m *module) callee(n cc.Node, name string, d *cc.Declarator) (*funcSym, error) {
	t, err := m.aliasTarget(name)
	if err != nil {
		return nil, err
	}
	if t != nil {
		name, d = t.Name(), t // an alias of a function is a call of the target
	}
	if f := m.funcs[name]; f != nil {
		return f, nil
	}
	return m.importDeclared(name, name, n, d)
}

// importDeclared imports env.name, under the key of m.funcs, with the
// signature of d's declaration.
func (m *module) importDeclared(key, name string, n cc.Node, d *cc.Declarator) (*funcSym, error) {
	ft, ok := d.Type().(*cc.FunctionType)
	if !ok {
		return nil, unsupported(n, "call of a non-function")
	}
	sg, err := signature(n, ft)
	if err != nil {
		return nil, err
	}
	return m.importFuncAs(key, name, sg), nil
}

// libFunc is the function the generated code calls under the compiler-rt name
// name, whose signature is sg: the import, made once. A function of this unit
// that has the name with another wasm type (`int __addtf3();`) cannot be the
// callee, and the compilation is refused (checkLibClash) instead of emitting
// a call that does not validate.
func (m *module) libFunc(name string, sg sig) *funcSym {
	f := m.funcs[name]
	if f == nil {
		return m.importFunc(name, sg)
	}
	if m.wasmType(f.sig) != m.wasmType(sg) && m.libClash == "" {
		m.libClash = name
	}
	return f
}

// checkLibClash refuses a unit that declares or defines a compiler-rt routine
// the generated code calls, with another type than the routine's.
func (m *module) checkLibClash() error {
	if m.libClash == "" {
		return nil
	}
	return &Unsupported{Pos: m.libClash, What: "declaration of '" + m.libClash + "' with another type than the compiler-rt routine the generated code calls"}
}

// importFunc imports env.name with the given signature.
func (m *module) importFunc(name string, sg sig) *funcSym {
	return m.importFuncAs(name, name, sg)
}

// importFuncAs imports env.name under the key of m.funcs; a key that is not
// an identifier keeps the import apart from a function of this unit that has
// the same name.
func (m *module) importFuncAs(key, name string, sg sig) *funcSym {
	m.o.Imports = append(m.o.Imports, wasm.Import{Name: name, Type: m.wasmType(sg)})
	f := &funcSym{pos: len(m.o.Imports) - 1, sig: sg}
	f.sym = m.symbol(wasm.Symbol{Kind: wasm.SymFunction, Flags: wasm.SymUndefined})
	m.funcs[key] = f
	return f
}

// libraryShadowed returns the import of the library function name, which a
// call of its __builtin_ spelling reaches, when this unit defines a static
// function of that name: clang calls the library's, not the static one (gcc
// torture 921007-1.c). It is nil when the unit defines no such function.
func (m *module) libraryShadowed(n cc.Node, name string, d *cc.Declarator) (*funcSym, error) {
	if def := m.defs[name]; def == nil || def.Linkage() != cc.Internal {
		return nil, nil
	}
	if f := m.funcs["lib:"+name]; f != nil {
		return f, nil
	}
	return m.importDeclared("lib:"+name, name, n, d)
}

// declaration handles a file-scope declaration: typedefs and prototypes
// emit nothing; an object definition, tentative or not, gets a segment.
func (m *module) declaration(decl *cc.Declaration) error {
	if decl.Case != cc.DeclarationDecl {
		return nil // _Static_assert
	}
	for il := decl.InitDeclaratorList; il != nil; il = il.InitDeclaratorList {
		id := il.InitDeclarator
		d := id.Declarator
		m.noteAlias(d)
		switch {
		case d.IsTypename():
			continue
		case d.Type().Kind() == cc.Function:
			continue
		case d.IsExtern() && id.Case != cc.InitDeclaratorInit:
			continue // defined elsewhere; referenced lazily
		}
		m.noteDefinition(d)
		if err := m.object(d, id); err != nil {
			return err
		}
	}
	return nil
}

// maxObject bounds a static object's size: the object is built in memory
// here, and the text may be an untrusted cell.
const maxObject = 16 << 20

// object defines a file-scope object in its own segment, named as clang
// names them (.data.x, .bss.x).
func (m *module) object(d *cc.Declarator, id *cc.InitDeclarator) error {
	t := d.Type()
	size, err := objectSize(d, id, true)
	if err != nil {
		return err
	}
	if size > maxObject {
		return unsupported(d, "file-scope object larger than the limit")
	}
	if !storable(t) {
		return unsupported(d, "file-scope object of type "+typeName(t))
	}
	name := d.Name()
	prev := m.data[name]
	if prev != nil && prev.defined {
		if id.Case == cc.InitDeclaratorInit {
			seg := &m.o.Segments[prev.seg]
			if int64(len(seg.Init)) < size {
				return unsupported(d, "definition larger than its tentative one")
			}
			clear(seg.Init)
			m.used -= relocBytes * int64(len(seg.Relocs))
			seg.Relocs, seg.Name = nil, ".data."+name
			return m.initSegment(prev.seg, id.Initializer)
		}
		return nil // another tentative definition
	}
	if err := m.room(d, size); err != nil {
		return err
	}
	// The alignment includes an aligned attribute or _Alignas on d.
	align := max(t.Align(), d.Alignas(), 1)
	seg := wasm.Segment{Name: ".bss." + name, Align: alignLog2(align), Init: make([]byte, size)}
	if id.Case == cc.InitDeclaratorInit {
		seg.Name = ".data." + name
		// The segment is placed after its initialiser, which may place
		// others (a compound literal, a string): its bytes are reserved
		// meanwhile, so that they count against what the initialiser adds.
		m.used += size
		err := m.staticInit(&seg, id.Initializer)
		m.used -= size
		if err != nil {
			return err
		}
	}
	idx := m.addSegment(seg)
	if prev != nil {
		// Referenced before its definition: define the symbol in place.
		prev.defined, prev.seg = true, idx
		m.o.Symbols[prev.sym] = wasm.Symbol{Kind: wasm.SymData, Flags: linkFlags(d), Name: name, Index: uint32(idx), Size: uint32(size)}
		return nil
	}
	ds := &dataSym{defined: true, seg: idx}
	ds.sym = m.symbol(wasm.Symbol{Kind: wasm.SymData, Flags: linkFlags(d), Name: name, Index: uint32(idx), Size: uint32(size)})
	m.data[name] = ds
	return nil
}

const moduleTooLarge = "module larger than the limit"

// room refuses, at n, size more bytes of the object when they would take
// it past MaxModuleBytes. Each object and body is bounded on its own, but
// not their number: "char a[1<<24];" is a few bytes of source and 16 MiB
// of memory here, so the check comes before the bytes are allocated.
func (m *module) room(n cc.Node, size int64) error {
	if size > int64(m.lim.MaxModuleBytes)-m.used {
		return unsupported(n, moduleTooLarge)
	}
	return nil
}

// addSegment places seg after the last one, at its alignment, and counts
// its bytes and its padding. The offsets are computed in 64 bits: an
// alignment past 2^32 is clamped there, beyond any limit, so a segment
// after another one is refused by CompileLimits instead of wrapping to
// offset 0. (A first segment sits at 0, aligned to anything.)
func (m *module) addSegment(seg wasm.Segment) int {
	a := int64(1) << min(seg.Align, 32)
	off := (m.dataEnd + a - 1) &^ (a - 1)
	end := off + int64(len(seg.Init))
	m.used += end - m.dataEnd
	m.dataEnd = end
	seg.Offset = uint32(off)
	m.o.Segments = append(m.o.Segments, seg)
	return len(m.o.Segments) - 1
}

// stringLiteral returns the local data symbol of a string literal of n
// bytes (its array type's size), in a .rodata segment as clang's .L.str.
func (m *module) stringLiteral(v string, n int64) uint32 {
	init := make([]byte, n)
	copy(init, v)
	key := string(init)
	if sym, ok := m.strings[key]; ok {
		return sym
	}
	name := fmt.Sprintf(".L.str.%d", len(m.strings))
	seg := wasm.Segment{Name: ".rodata." + name, Init: init}
	if strings.IndexByte(key, 0) == len(key)-1 {
		// Mergeable only when the one NUL is the last byte: wasm-ld splits
		// a strings segment at each NUL ("\0right" lost its tail).
		seg.Flags = wasm.SegStrings
	}
	idx := m.addSegment(seg)
	sym := m.symbol(wasm.Symbol{Kind: wasm.SymData, Flags: wasm.SymBindingLocal, Name: name, Index: uint32(idx), Size: uint32(n)})
	m.strings[key] = sym
	return sym
}

// storable reports whether objects of type t can be laid out by the
// generator: scalars, structures, unions and arrays of them.
func storable(t cc.Type) bool {
	if _, ok := scalarOf(t); ok || isLD(t) || isI128(t) {
		return true
	}
	if a, ok := t.(*cc.ArrayType); ok && !a.IsVLA() {
		return storable(a.Elem())
	}
	// A structure or union is bytes; a member of a type the generator does
	// not compile yet is refused where it is used.
	return isAggregate(t) && !t.IsIncomplete() && t.Size() >= 0 && !hasVLA(t)
}

func alignLog2(n int) uint32 {
	var l uint32
	for 1<<l < n {
		l++
	}
	return l
}

// staticLocal defines a block-scope object with static storage duration
// (C11 6.2.4p3) in its own segment, with a local symbol named as clang
// names it, fn.name (fn.name.1, … for another one of the same name). The
// symbol exists before the initialiser runs, which may take its address.
func (m *module) staticLocal(fn string, d *cc.Declarator, id *cc.InitDeclarator) error {
	if _, ok := m.locals[d]; ok {
		return nil
	}
	t := d.Type()
	size, err := objectSize(d, id, true)
	if err != nil {
		return err
	}
	if size > maxObject {
		return unsupported(d, "static local larger than the limit")
	}
	if !storable(t) {
		return unsupported(d, "static local of type "+typeName(t))
	}
	if err := m.room(d, size); err != nil {
		return err
	}
	name := fn + "." + d.Name()
	for i := 1; m.localNames[name]; i++ {
		name = fmt.Sprintf("%s.%s.%d", fn, d.Name(), i)
	}
	m.localNames[name] = true
	seg := wasm.Segment{Name: ".bss." + name, Align: alignLog2(max(t.Align(), d.Alignas(), 1)), Init: make([]byte, size)}
	if id.Case == cc.InitDeclaratorInit {
		seg.Name = ".data." + name
	}
	idx := m.addSegment(seg)
	ds := &dataSym{defined: true, seg: idx}
	ds.sym = m.symbol(wasm.Symbol{Kind: wasm.SymData, Flags: wasm.SymBindingLocal, Name: name, Index: uint32(idx), Size: uint32(size)})
	m.locals[d] = ds
	if id.Case == cc.InitDeclaratorInit {
		return m.initSegment(idx, id.Initializer)
	}
	return nil
}

// initSegment runs staticInit on segment idx. It works on a copy written
// back by index: a string literal in the initialiser appends a segment,
// which may move m.o.Segments, and a pointer into it would then write the
// relocations to the old array (the static `{"foo" + 1}` of pr53084.c
// read 0).
func (m *module) initSegment(idx int, ins ...*cc.Initializer) error {
	seg := m.o.Segments[idx]
	err := m.staticInit(&seg, ins...)
	m.o.Segments[idx] = seg
	return err
}

// global returns the data symbol of the file-scope object declared by d,
// an undefined symbol when it is defined elsewhere.
func (m *module) global(n cc.Node, d *cc.Declarator) (*dataSym, error) {
	t, err := m.aliasTarget(d.Name())
	if err != nil {
		return nil, err
	}
	if t != nil {
		d = t // the alias is the same storage as its target
	}
	if ds := m.data[d.Name()]; ds != nil {
		return ds, nil
	}
	if !storable(d.Type()) {
		return nil, unsupported(n, "object of type "+typeName(d.Type()))
	}
	ds := &dataSym{}
	ds.sym = m.symbol(wasm.Symbol{Kind: wasm.SymData, Flags: wasm.SymUndefined, Name: d.Name()})
	m.data[d.Name()] = ds
	return ds, nil
}

// finish fixes the function indices: imports first, then definitions.
func (m *module) finish() {
	imports := uint32(len(m.o.Imports))
	index := func(f *funcSym) uint32 {
		if f.defined {
			return imports + uint32(f.pos)
		}
		return uint32(f.pos)
	}
	for _, f := range m.funcs {
		m.o.Symbols[f.sym].Index = index(f)
	}
	for _, c := range m.calls {
		wasm.PutPaddedULEB(m.o.Funcs[c.fn].Body[c.offset:], index(c.callee))
	}
	m.o.Memory = len(m.data) != 0 || len(m.strings) != 0 || len(m.locals) != 0 || len(m.complits) != 0 || m.o.StackPointer
}

// stackPointer returns the symbol of env.__stack_pointer, importing it.
func (m *module) stackPointer() uint32 {
	if !m.o.StackPointer {
		m.o.StackPointer = true
		m.sp = m.symbol(wasm.Symbol{Kind: wasm.SymGlobal, Flags: wasm.SymUndefined, Index: 0})
	}
	return m.sp
}
