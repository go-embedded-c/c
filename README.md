# c — C for go-notebook cells, in pure Go

`github.com/go-embedded-c/c` is the start of a C implementation written in Go
(`CGO_ENABLED=0`), meant to be embedded in Go programs and to run in the
browser through WebAssembly — it will back the ` ```c ` cells of
[go-notebook](https://github.com/go-notebook) the way
[rbgo](https://github.com/go-embedded-ruby/ruby) backs its Ruby cells and
[go-embedded-julia/julia](https://github.com/go-embedded-julia/julia) its Julia
cells.

The plan is [go-scikit/roadmap `bib/c-cpp.md`](https://github.com/go-scikit/roadmap/blob/main/bib/c-cpp.md):
parse with [modernc.org/cc/v4](https://pkg.go.dev/modernc.org/cc/v4), write a
C → wasm32 code generator and a cell runtime sharing one memory and one
function table, run on [wazero](https://github.com/tetratelabs/wazero) (desktop)
and the browser's engine (playground), with wasi-libc as the libc. Every stage
is checked against a reference, never against expectations written by hand.

## Status

| milestone | contents | state |
|---|---|---|
| M0 oracle harness | `internal/oracle`, `cmd/coracle`, golden file, corpus runner, cc/v4 parse smoke test | **done** |
| M1 front end | package `cell`: splitter, declaration/statement classification, hoisting, embedded headers, defines/uses with `Def`, prelude; go-notebook's C language is built on it (v0.2.1). The wasm32 `ABI` is not yet upstreamed. | **done** |
| M2 code generator | package `wasmgen`, cc/v4 AST → relocatable wasm32 object; design in [docs/design-m2.md](docs/design-m2.md). W1–W3, W4a–W4d and W5–W7 are done: object writer, the `wasm-ld` + wazero harness against clang, integer expressions, locals, globals, calls, control flow structured after Ramsey (2022), memory (pointers, arrays, the linear-stack frame, string literals, static addresses), structures and unions with the BasicCABI passing rules, variadic functions, static locals and `__func__`, `?:` without a middle operand, case ranges, `main(argc, argv)`, `float`, `double` and `long double` (binary128), `float`, `double`, `long double` and GNU integer `_Complex` (parts of `char`, `short` and wider), bit-fields, compound literals, `goto`, function pointers and the computing GCC builtins (`alloca`, `*_overflow`, the quiet comparisons, bit counts, `fabs`/`copysign`/`inf`/`nan`, `isinf`/`signbit`, `ffs`, `bswap`), address constants of members (`&s.m`, `&p->m`), `asm` statements with an empty template, the `mode`, `packed` and `alias` attributes (variables and functions defined in the unit), clang's bit-field layout and promotion, statement expressions, labels as values, irreducible loops, GNU vectors, casts to a union, `__int128`, block-scope variable-length arrays, variable-length array parameters and `wchar_t` arrays initialised from a wide string literal, `__label__` local label declarations (also inside statement expressions) and the static initialisation of a flexible array member (the outermost structure of an object of static storage duration, as clang accepts it; [GCC, Zero Length](https://gcc.gnu.org/onlinedocs/gcc/Zero-Length.html)). 1702 gcc torture files run as under clang | **in progress** |
| M3 cell runtime | shared memory/table session, cell linker, WASI host, limits | planned |
| M4 – M5 | notebook bridge, conformance and performance | planned |

There is no compiler here yet: nothing in this repository executes C except the
oracle's clang.

## The oracle

The reference is **clang 23.1.4** (`llvmorg-23.1.4`) compiling to
`wasm32-wasip1` against a **wasi-libc** sysroot (commit `d9ad2d11991c`), and the
resulting module run under **wazero v1.12.0** — the engine our kernel will use.
Same ABI, same libc, same engine: a difference between the oracle and our
compiler is a compiler difference. "Correct" means the same exit status and the
same stdout/stderr bytes.

```
go install github.com/go-embedded-c/c/cmd/coracle@latest
export CORACLE_HOME=$HOME/coracle-home
coracle toolchain          # downloads LLVM 23.1.4 (sha256-checked), builds the sysroot
coracle version
coracle run prog.c         # compile with the oracle, run, relay stdout/stderr/status
```

`coracle toolchain` needs `zstd`, `tar`, `git` and `cmake`; it is idempotent,
and pinned for macOS arm64 and Linux amd64. Tests that need the toolchain skip
cleanly without it (`CORACLE_REQUIRE=1` turns the skip into a failure; CI sets
it). `CORACLE_CLANG` and `CORACLE_SYSROOT` point at an existing toolchain
instead; the clang version is checked and anything but 23.1.4 is refused.

Runs are bounded: a wall-clock timeout, a memory limit in wasm pages (a guest
`malloc` past it returns NULL), a cap on stdout and stderr, and a deterministic
random source and clock.

| command | what it does |
|---|---|
| `coracle golden` | regenerates `testdata/programs.golden` from the 13 programs in `testdata/programs/` |
| `coracle corpus --dir D` | compiles and runs every `.c` below D with the oracle; one line per file |
| `coracle parse --dir D [--check]` | runs cc/v4 over every `.c` below D |
| `coracle predefined` | regenerates `internal/cparse/predefined.h` from the oracle clang |

### Corpora

Neither is committed: the gcc testsuite is GPL (used as test input only) and
c-testsuite licenses each test in its own `.otag` file. CI fetches them by
commit.

| corpus | revision | files |
|---|---|---|
| gcc `gcc.c-torture/execute` | gcc 15.2.0, `5115c7e447fc` | 1 890 |
| c-testsuite `tests/single-exec` | `5c7275656d75` | 220 |

Oracle over the corpora (`-O0`, `-std=gnu89` for gcc, `gnu17` for c-testsuite):

| corpus | pass | clang refuses | trap | other |
|---|---|---|---|---|
| gcc torture execute | 1 627 | 177 | 86 | 0 |
| c-testsuite | 219 | 0 | 1 (`00187`) | 0 |

### cc/v4 smoke test

`internal/cparse` configures the front end by hand — a wasm32 `ABI`
literal, the predefined macros of the oracle clang, include paths into the
sysroot, no host compiler (`NewConfig` is not used). Files taken:

| corpus | preprocess + parse | + type check |
|---|---|---|
| gcc torture execute | 1 881 / 1 890 | 1 881 / 1 890 |
| c-testsuite | 218 / 220 | 217 / 220 |

Of the nine gcc refusals, eight are wasi-libc's own `#error` (`signal.h`,
`setjmp.h`, `sys/mman.h`) and one is C23 `f(...)`. Tests hold these as floors.
`cparse` still recovers any panic into a `*PanicError`, but `FuzzSource` now
fails on one: the panics and hangs it found in cc/v4 v4.30.5 are patched (below).

### The front end: `internal/cc`

The front end is modernc.org/cc/v4 v4.30.5 (BSD-3-Clause, `internal/cc/LICENSE`),
copied and patched by `go run ./internal/cmd/vendorcc --cc <module dir>`. Each
patch must match exactly once, so a new cc/v4 release cannot skip one, and
`TestInternalCCIsGenerated` checks the copy against the generator. The patches:

- `Config.MaxExpansion` bounds the tokens macro replacement produces (#11).
  Without it, `#define D(a) ((a)+(a))` nested 40 deep, 154 bytes, asks for
  2^40 tokens and never returns.
- A file missing from `Config.FS` is not opened, nor probed by
  `__has_include`, on the host file system (#4).
- The inputs that `FuzzSource` found panicking or hanging are now errors
  (#2). Each is in `formerPanics`, or `TestEmptyVariadicArguments`, with a
  valid control:
  - `#define` with no macro name;
  - `##` at either end of a replacement list (C11 6.10.3.3p1);
  - an argument list unterminated at the end of input;
  - `M()` for `M(A,...)`;
  - a non-constant bit-field width;
  - `0={#,`;
  - the end of input in a string, a character constant or a line splice;
  - `^` alone, which looped forever.

  A parser that keeps shifting the end of input is stopped after 4096 shifts.
- Three places where cc/v4 disagreed with clang on a gcc torture file:
  - enumeration constants have type `int` (C11 6.7.2.2p3), even when
    `UnsignedEnums` makes the enum type unsigned (`enum-2.c`);
  - GNU `__alignof__` of an expression does not decay it (`align-3.c`);
  - `Config.FunctionAlign` sets the alignment of a function without an
    `aligned` attribute; clang gives 4 on wasm32.

Upgrading cc/v4 means bumping `vendorcc.Version` and rerunning it.

## Cells (M1, in progress)

Package `cell` analyses a notebook C cell without a host compiler or a file
system, so it runs unchanged in the wasm playground:

```go
a := cell.Analyze(src, ctx, cell.Limits{}) // zero fields take DefaultLimits
// a.Diagnostics: line:col and byte offset in the cell
// a.Defines:     file-scope names, with their kind (function, variable, typedef, tag, enumerator, macro)
//                and Def: Definition, Tentative (`int x;`) or Declaration (a prototype, `extern int x;`, `struct s;`)
// a.Uses:        names defined by earlier cells that this cell reads
// a.Decls, a.Stmts: the cell's chunks, classified
ctx = ctx.Extend(a)    // what later cells see
```

A cell may mix declarations and statements: `int x = 2; printf("%d\n", x * x);`
is a cell. Each top-level chunk that cc/v4 parses as a declaration with a type
is one; the others (including `x = 3;`, which C89 would read as an implicit
`int` declaration) are statements, run in order by the cell's function. Later
cells see earlier declarations: functions as prototypes, objects without their
initialiser (bib/c-cpp.md §2.5).

Initialised objects are hoisted, as cling does: the declaration stays at file
scope and the initialisation runs as an assignment in source order, so
`int i = 1; i++; int j = i;` leaves `j == 2`. Aggregates (`= {…}`), arrays and
`const` objects keep their static initialiser, which C then requires to be
constant.

The headers a cell can `#include` are embedded (`headers`): wasi-libc's for
wasm32-wasip1 and clang's own C headers, at the oracle's pinned revisions.
`setjmp.h` and `signal.h` stop with wasi-libc's `#error`, as under clang.

**Security.** A cell is untrusted text. `Limits` bound it: 1 MiB of source,
256 levels of brackets, 65 536 tokens of macro expansion. The last limit stops
expansion bombs in well under a second (`TestExpansionBombsRefused`). The code
generator's `wasmgen.Limits` refuse a function body over 1 MiB and a static
object over 16 MiB before allocating it, and an object file over 256 MiB in all
(`TestModuleLimit`). A cell cannot read the host file system, by two independent layers:

- `cell` refuses before the front end runs: only literal includes of embedded
  headers, no `#line`, `#include_next` or `__has_include`, and no `#define` of
  a word that occurs in an include path.
- `internal/cc` does not fall back to the host. `TestHostFilesUnreachable`
  checks both layers, against a control that reads the host file.

## Code generator (M2, in progress)

`wasmgen.Compile(ast, file)` turns a checked translation unit into a
relocatable wasm32 object in the tool-conventions `Linking.md` format: the
format clang writes and wasi-libc's `libc.a` is made of. Until the cell
linker of M3 exists, `oracle.Link` links the object with the pinned
`wasm-ld`, `crt1.o` and `libc.a`. Tests then run the program in the same
wazero as clang's, and compare exit status and output (`TestAgainstClang`).

W2 compiles the following:

- functions with integer parameters and results;
- integer locals and file-scope objects: initialised, tentative, `static`
  and `extern`;
- every integer operator except `&&`, `||` and `?:`, with C's conversions
  at each width from `_Bool` to `long long`;
- assignment, compound assignment, `++`/`--` and the comma operator;
- direct calls, to functions defined in the unit or imported. A K&R call of
  an undeclared `exit` or `abort` gets the library's signature, as under
  clang. `abs`, `labs` and `llabs` are computed inline, as clang does.
- calls without a prototype (C17 6.5.2.2p6, undefined when the arguments do
  not match the definition), as clang lowers them: a function of another
  unit declared `f()` takes the signature of the call's promoted arguments
  (`strlen ()` called with a `char *` is `(i32) -> i32`; every call must
  give the same one, or the call is refused); a call of a function defined
  in the unit with more arguments than parameters evaluates and drops the
  extra ones, and with fewer gives the missing scalar parameters zero
  (clang's wrapper, `WebAssemblyFixFunctionBitcasts`, which passes an
  undefined value); a call through a pointer to `T (*)()` is a
  `call_indirect` of the arguments' signature, and traps, as under clang,
  when the pointee's differs. A `__builtin_` library call is the library's,
  not a static function of the same name.
- an old-style (K&R) definition takes its parameters as promoted (`char`,
  `short`, `_Bool` as `int`, `float` as `double`; C17 6.9.1p10, N2310 draft)
  and converts them to the declared types on entry, so `f(300)` for a `char`
  parameter sees 44, as under clang.
- `main` with parameter types clang rejects (more than three, a first
  parameter other than `int`, a second or third other than `char **`) is
  refused with clang's diagnostic.

W3 adds control flow:

- `if`/`else`, `while`, `do`, `for`, `break`, `continue`, `return`, and
  `switch` with fall-through and `default`. These are lowered to a graph of
  basic blocks, then structured into wasm `block`, `loop`, `if` and `br` by
  Ramsey's dominator-tree translation ("Beyond Relooper", ICFP 2022).
- `&&`, `||` and `?:` become wasm `if`s with a result inside the
  expression.

W4a adds memory:

- Pointers, with arithmetic, differences and unsigned comparisons.
- Arrays, multi-dimensional too, and string literals.
- Objects whose address is taken, in a frame on the linear stack. The
  frame is reached through `__stack_pointer`, as BasicCABI.md and clang
  lay it out. The prologue copies address-taken parameters into the frame,
  and every return restores the stack pointer.
- Static initialisers that hold addresses, written as
  `R_WASM_MEMORY_ADDR_I32` data relocations.
- Like clang, an assignment evaluates its right operand before the left
  one. `x[0] |= f()` can observe the difference when `f` changes `x[0]`.

W4b adds structures and unions:

- Members through `.` and `->`, anonymous members, nested aggregates,
  arrays of them, and their initialisers, static or not.
- Assignment, `?:` and the comma operator on whole structures. Each copies
  the bytes with `memory.copy`.
- Passing and returning them as BasicCABI.md specifies:
  - a structure or union holding a single scalar travels as that scalar;
  - an empty one is not passed at all;
  - any other is passed through a pointer to a copy the caller makes, and
    is returned through a pointer the caller passes first.
- Bit-fields are still refused, in members and in initialisers (W6).

W4c adds variadic functions:

- A call stores the arguments matched by `...` in a buffer in the
  caller's frame and passes its address as the last parameter. This is
  BasicCABI.md's rule, laid out the way LLVM's WebAssembly backend lays it
  out: each argument after the default argument promotions, at its
  alignment.
- `va_start`, `va_arg`, `va_end` and `va_copy` read that buffer as clang
  does: 4-byte slots, aligned up for a wider type, and a pointer for a
  structure passed indirectly. A structure whose only scalar is a `char` or
  a `short` goes by value in the low bytes of one slot (measured with clang
  23.1.4: it is an `i8` or `i16` argument).
- An undeclared `printf` calls wasi-libc's `printf`, as under clang. So
  do `puts`, `putchar`, `malloc`, `free`, and the `mem*` and `str*`
  functions of `<string.h>` that cc/v4 declares as builtins.
- Compound literals (C11 6.5.2.5):
  - In a function, a literal gets a frame slot and is initialised each
    time it is evaluated; what its list does not name is zero.
  - At file scope, it gets a segment of its own (`.compoundliteral.N`).
  - A literal of incomplete array type, `(int[]){…}`, is refused.
- A function defined as `f()` and called with arguments gets them
  evaluated and dropped. That is what clang's wrapper does
  (`WebAssemblyFixFunctionBitcasts`, direct calls only).
- A `float` argument is promoted to `double`.

W4d adds:

- Static locals. Each gets a segment and a local symbol named
  `function.name`, as clang names it. It is initialised once, in the data.
- `int main(int argc, char *argv[])`, defined as `__main_argc_argv`
  (BasicCABI.md, "User entrypoint"), which wasi-libc calls with the
  arguments. A `main` with other parameters (`main (int argc)`, `main (int,
  char **, char **)`) stays a plain `main`, as clang emits it: nothing calls
  it, and the program traps (`unreachable`), as under clang.
- unnamed parameters in a definition (`int f (int, char *) { … }`).

W5 adds `float` and `double`, as wasm's `f32` and `f64`. Every operation
is the one clang emits at `-O0` (checked with `llvm-objdump`):

- A conversion to an integer type saturates (`trunc_sat`).
- A conversion to `_Bool`, `!x` and a controlling expression compare with
  zero, so NaN is true.
- Negation is `f.neg`, so `-(+0.0)` is `-0.0`.
- A floating literal is rounded once, from its text, to its own type.
- GNU vector types are described below, after the complex types; they
  were read as their element type before W5 refused them. `long double`
  (binary128) is described below.

W6 adds bit-fields:

- A read loads the field's storage unit and extracts the bits. It
  sign-extends them when the declared type is signed; a plain `int`
  bit-field is signed, as in clang.
- A write loads the unit, clears the field's bits, ORs the new ones in
  and stores the unit back. The neighbouring fields keep their values.
- Initialisers set the bits, in the data for a static object and in the
  frame for a local one. The value of an assignment is the stored value,
  truncated to the width.
- cc/v4 laid bit-fields out by its own rule, which is not clang's. For
  example, `struct { unsigned long long f:44; _Bool g:1; short h; }` had
  `h` at 8 and size 16, where clang has 6 and 8. The front end now uses
  the rule of the Itanium ABI, which gcc and clang follow on every target
  but Microsoft's (go-embedded-c/c#29). Its constant `sizeof`, `_Alignof`
  and `offsetof` agree with clang's.
  - A bit-field goes at the next free bit, unless it would straddle a
    boundary of its type's alignment.
  - A zero-width bit-field moves the next member to its type's boundary.
  - An unnamed bit-field does not align the structure.
  - A packed bit-field goes at the next free bit. Its storage unit is the
    bytes it spans, rounded to 1, 2, 4 or 8, and may be misaligned. One
    that spans 9 bytes is refused.
- A bit-field's type in expressions follows clang's promotion
  (`isPromotableBitField`, as gcc does), whatever its declared type:
  - narrower than `int`: `int`;
  - as wide as `int`: `int` or `unsigned int`, by the declared type's
    signedness;
  - wider: the declared type.

  So `long long x:24` is an `int`. It is read in its 64-bit unit and then
  converted.

Statement expressions, GNU C's `({ … })`, take the value of their last
expression statement; when the last item is not an expression, they are
`void`.

- The body may hold declarations, loops, a `switch`, `break` and
  `continue` inside them, and `return`.
- The body is compiled as a graph of its own and structured like a function
  body, wrapped in a wasm `block` that is its only exit. It is emitted inline
  in the enclosing expression, so values already on the stack stay under it.
  The value goes out through a local.
- A structure, union or vector value is copied into a frame temporary,
  whose address goes out. It is a copy, as the value of an assignment is:
  `d = ({ struct A x = s; s.b = 7; x; })` gives `d` the old `s`.
- Jumping into a statement expression is not permitted (GCC manual). Jumping
  out of one with `break`, `continue` or `goto` is permitted by GCC and
  refused here, as are a label and a `goto` inside one.

The conditional with an omitted middle operand, `x ?: y`
([GCC, Conditionals](https://gcc.gnu.org/onlinedocs/gcc/Conditionals.html)),
is `x ? x : y` with `x` evaluated once, volatile reads included.

- `x` is evaluated into a local (a frame slot for `long double` and
  `__int128`) that the condition and the middle position both read. The type
  is that of `x ? x : y`. A constant `x` works in a static initialiser and
  in `sizeof`.
- A complex, vector or aggregate `x` is refused by name.

Case ranges, `case lo ... hi:`
([GCC, Case Ranges](https://gcc.gnu.org/onlinedocs/gcc/Case-Ranges.html)),
compile to one unsigned compare, `(v - lo) <=u (hi - lo)`, whatever the width,
so `case 0 ... 0xffffffffffffffffULL` costs the same as `case 1 ... 2`.

- Both bounds are converted to the promoted type of the controlling
  expression, as clang does: `case 0 ... 0xffffffff` on an `int` becomes
  `0 ... -1`, which is empty.
- An empty range (lo > hi) matches nothing and conflicts with nothing; clang
  and GCC only warn.
- A range that overlaps another case or range, or repeats a value, is an
  error in clang and GCC alike, and a `*wasmgen.Invalid` here. It is found in
  O(n log n) once per switch, so a switch of 20000 ranges compiles in bounded
  time and memory.

A cast to a union, GNU C's `(union U) e` (GCC manual, Cast to a Union
Type), is a union whose member of `e`'s type holds `e`: a zeroed frame
temporary with that member stored. A union with no member of that type,
and a `long double` member, are refused.

`asm` statements with an empty template, the optimisation barriers of the
gcc torture tests (`asm volatile ("" : : : "memory")`, `asm ("" : "+r" (x))`,
`asm ("" : "=r" (x) : "0" (y))`), compile to what their operands say, since
no instruction runs:

- an input is evaluated;
- a `+` output keeps its value, its lvalue evaluated once;
- a `=` output tied to an input by its number receives that input, as
  their shared register carries it through;
- an untied `=m` output keeps its value;
- clobbers do nothing, since the generator keeps no value in a register
  across statements.

Refused: a template that is not empty, a named operand, `asm goto`, and an
untied `=` output that is not memory, whose value would be whatever the
register held.

cc/v4 ignored two GNU attributes that change the layout of data, and the
front end (patches in `internal/cmd/vendorcc`) now implements them:

- `mode` (`unsigned int __attribute__((mode(QI)))`) gives the declaration
  the type of the mode's width: `QI`, `HI`, `SI`, `DI`, `byte`, `word`,
  `pointer`, and `SF`/`DF` for floating types. An integer keeps the signedness
  of the declared type, and an enumeration that of its underlying type, as in
  clang. cc/v4 had left the type its declared size (4 bytes where clang makes
  it 1).
- `packed` on the definition of a struct or union packs each member. On a
  member, it packs that member. A packed member has alignment 1 unless an
  `aligned` attribute asks for more. cc/v4 had kept the unpacked layout
  (`sizeof` 24 where clang gives 11).

Both are refused where nothing applies them: in a type name, before a member,
on an `enum`. They are also refused on what is not implemented yet: `TI`
(go-embedded-c/c#42). A mode on a vector type applies to its element, and
the vector keeps its size, as clang does. Packed bit-fields follow
the bit-field rule above.

The same patches fix a parser defect that dropped the middle values of an
attribute list of three or more, and panicked on a `,` after a refused first
value.

Function pointers:

- A function's address is its index in the indirect function table,
  which wasm-ld builds from the `R_WASM_TABLE_INDEX_*` relocations.
- A call through a pointer is `call_indirect` on the imported
  `__indirect_function_table`, as clang emits it. The pointer is
  evaluated first, then the arguments.
- Function pointers work in static initialisers, in structures, as
  arguments and in comparisons.
- A call through a pointer to a function without a prototype passes its
  arguments after the default promotions, and traps when the pointee's
  signature differs, as under clang (`pr67037.c`).

GCC builtins that compute rather than call a library function compile to
what clang 23.1.4 emits for wasm32:

- `__builtin_alloca` moves `__stack_pointer` down by the size rounded up
  to 16. The epilogue restores the value it had on entry, which frees the
  memory when the function returns.
- `__builtin_{add,sub,mul}_overflow`, at any operand and result width:
  - the exact value is computed in 128 bits;
  - the product of 64-bit operands goes through compiler-rt's
    `__multi3`, as clang's does.

  The `_p` forms are refused; clang does not know them.
- `isunordered`, `isgreater` and the other quiet comparisons are computed
  in the operands' common real type.
- `clz`, `ctz` and `popcount` (plain, `l` and `ll`), `expect`, `prefetch`,
  `unreachable` and `trap` are also supported.
- Floating-point builtins, for `float` and `double` (the `long double`
  forms are in the `long double` paragraph below):
  - `fabs` and `copysign`;
  - `inf` and `huge_val`;
  - `nan(s)` with the payload clang gives it: `s` read as an integer
    (`0x`, `0b`, `0o`, a leading `0` for octal, else decimal), its low
    significand bits kept, and the quiet bit set (`TryEvaluateBuiltinNaN`
    and `IEEEFloat::makeNaN`, LLVM 23.1.4). A string clang cannot read is
    refused;
  - all of these also in static initializers, negated or not, written as
    bits;
  - `isinf`, `isfinite`, `isnan` and `signbit`.
- Byte builtins: `ffs` (plain, `l` and `ll`) and `bswap16/32/64`.
- `fmax` and `fmin`, with `f` and `l` forms, call the library function, as
  clang does (C11 F.10.9.2: one NaN operand returns the other, which wasm's
  `f64.max` does not). The `l` forms call `fmaxl` and `fminl` with the
  binary128 convention of the arithmetic routines.
- `__builtin_classify_type(e)` is the constant clang gives the type of `e`,
  which is not evaluated: GCC's `enum type_class` (`gcc/typeclass.h`) with
  clang's collapsing, so every integer, `char` and enumeration is 1, a
  `_Bool` 4, a pointer, array, function or string 5, a floating type 8, a
  complex type 9, a structure 12, a union 13 and a GNU vector 19. A type
  outside these is refused.
- `__builtin_constant_p(e)` ([GCC, Other
  Builtins](https://gcc.gnu.org/onlinedocs/gcc/Other-Builtins.html)) is
  decided by the front end, as clang does at `-O0`, and `e` is not evaluated:
  1 for an expression without side effects that folds to a constant, a
  `const` object of arithmetic type with a constant initializer, a character
  of a string literal, the difference of two pointers into one object,
  `__builtin_inf`, `__builtin_nan` of a string literal and `__builtin_expect`
  of constants; for a pointer, 1 for a null constant or a string literal and
  0 for the address of an object; 0 for an aggregate. clang at `-O1` and
  above also asks the optimiser (`llvm.is.constant`), so the answer can
  differ by optimisation level; GCC's `bcp-1.c` checks the optimised answers
  only under `__OPTIMIZE__`.
- `__builtin_choose_expr(c, a, b)` is the chosen operand, the other one not
  evaluated; its type is the chosen operand's, so `sizeof`, a `void`
  operand, a structure and a static initialiser follow. A first operand that
  is not an integer constant is refused by the front end, and so is the call
  as the left side of an assignment.
- `__builtin_types_compatible_p(t1, t2)` is a constant. A vendorcc patch
  gives a type name the `const` and `volatile` of its specifiers, so
  `char *` and `const char *` are not compatible (`int` and `const int` are:
  top-level qualifiers are ignored).
- `__builtin_bcopy(src, dst, n)` copies with `memory.copy` when `n` is not
  0, as clang does; `__builtin_clrsb`, `clrsbl` and `clrsbll` are
  `clz(x < 0 ? ~x : x) - 1`, 32 bits for `int` and `long`, 64 for
  `long long` ([GCC, Bit Operation
  Builtins](https://gcc.gnu.org/onlinedocs/gcc/Bit-Operation-Builtins.html)).
- Library functions called by their `__builtin_` name go to wasi-libc:
  - `fprintf`, `sprintf` and `snprintf`;
  - `memmove`, `mempcpy`, `stpcpy`, `bzero`, `index` and `rindex`, with
    the library's signature, since cc/v4 does not declare them.

  `__builtin_fputs` is refused, because clang does not know it.
  `__builtin_imaxabs` is refused too: cc/v4 would type the undeclared
  call `int` where clang keeps `intmax_t`.
- A pointer to a variable-length array is a plain pointer whose step is
  known only at run time, and cc/v4's is not that size. A parameter
  `char a[2][n]`, `char (*p)[n]` or `int a[][n][3]` is supported: on entry
  each variable dimension of the pointee is evaluated once, for its effects
  (C11 6.9.1p10), and the element's size, the product of the dimensions and
  the base size in 32 bits, is kept in a local; `p + i`, `i + p`, `p - i` and
  `p[i]` scale by it. Refused by name: `p - q`, `p += n`, `p++` and `--p` on
  such a pointer, a cast to one, and one that is a local, not a parameter.

`__int128` and `unsigned __int128` are 16 bytes aligned to 16, held in
memory like `long double`, and passed as clang does (probed with
`--target=wasm32-wasip1`): a parameter is two `i64`, low half then high
half; a result goes through the first parameter, a pointer to the caller's
memory. Addition, subtraction, negation, the bitwise operators, shifts by a
constant, comparisons and conversions to and from the integer types are
inlined on the two halves, as clang does. Multiplication, division,
remainder and shifts by a variable call compiler-rt (`__multi3`, `__divti3`,
`__udivti3`, `__modti3`, `__umodti3`, `__ashlti3`, `__lshrti3`,
`__ashrti3`), and conversions to and from floating types call
`__float(un)ti(sf|df|tf)` and `__fix(uns)(sf|df|tf)ti`. Constants fold
modulo 2^128. Refused: a structure holding an `__int128` as a parameter or a
result, a cast of one to a union, a non-constant static initializer, a
compound assignment of a scalar, pointer or floating left operand by an
`__int128`, a compound assignment of an `__int128` by a `long double`, and
`<<=`/`>>=` of a scalar by an `__int128`.

`long double` is IEEE binary128, 16 bytes aligned to 16 (BasicCABI.md). It
is not a wasm scalar: it is a 16-byte memory object, and every operation
calls compiler-rt's soft-float routines, as clang 23.1.4 emits them
(probed with `-S`):

- A parameter is two `i64`, low half first, spilled to a 16-byte frame
  slot; a result goes through the `sret` pointer, as a structure's does. A
  value of type `long double` evaluates to the address of its object, or of
  a frame temporary.
- `+ - * /` are `__addtf3`, `__subtf3`, `__multf3` and `__divtf3`;
  comparisons are `__lttf2`, `__letf2`, `__gttf2`, `__getf2`, `__eqtf2` and
  `__netf2` compared with 0, so a NaN makes `<`, `<=`, `>`, `>=` and `==`
  false and `!=` true. A truth value, `!x` and a condition are
  `__netf2(x, 0)`; negation flips the sign bit of the high half.
- Conversions go through `__extendsftf2`, `__extenddftf2`, `__floatsitf`,
  `__floatunsitf`, `__floatditf` and `__floatunditf` in, and `__trunctfsf2`,
  `__trunctfdf2`, `__fixtfsi`, `__fixunstfsi`, `__fixtfdi` and `__fixunstfdi`
  out. A conversion to `_Bool` compares with zero.
- Locals, globals, members, arrays, compound assignment, `++` and `--`, `?:`,
  calls, and variadic arguments (16 bytes at a 16-byte boundary of the
  buffer) and `va_arg` work.
- A static initialiser writes the 16 bytes of the value, computed exactly
  with `math/big`: a literal is parsed once to 113 bits, each operation is
  rounded to 113 bits, and an overflow becomes infinity, as clang's APFloat
  does. cc/v4's own folded value (256 bits) is not used. A subnormal
  result is refused.
- Builtins: `fabsl`, `copysignl`, `infl`, `huge_vall`, `nanl` (the low 112
  bits of the payload and bit 111 set; a string longer than 18 characters
  is refused), `isinf`, `isfinite`, `isnan`, `signbit` and `signbitl`, and
  the quiet comparisons, on long doubles.
- Refused by name: `struct { long double x; }` as a parameter or a result
  (clang passes it as two `i64`, which is not what the other structures
  do), `_Complex long double`, a compound assignment such as `k %= ld` of a
  scalar, and `__builtin_isinfl` and `__builtin_isnanl`, which clang does
  not know either.

`float _Complex` and `double _Complex` (C11 Annex G):

- BasicCABI.md represents a complex value as a struct of its two parts, real
  then imaginary. So it is an aggregate here: passed through a pointer,
  returned through `sret`, copied, stored and laid out like a struct of two
  members.
- An expression of complex type evaluates to the address of its two parts:
  the object of an lvalue, or a frame temporary.
- What clang emits (probed with `-S`):
  - `+` and `-` work part by part. With a real operand, clang does not
    convert it to complex but keeps the other operand's imaginary part as
    it is, so `-0.0` stays `-0.0`. It folds constants the same way, and so
    does this generator.
  - `*` of two complex values is `__mulsc3`/`__muldc3`, which applies Annex
    G's recovery of infinities. With a real operand, `*` works part by part.
  - `/` is `__divsc3`/`__divdc3`, a real dividend included; a real divisor
    divides each part.
  - `-z` negates both parts, and `~z` (GNU conjugate) the imaginary part.
  - `==` and `!=` compare both parts.
  - In a scalar context, a complex value is its real part. As a truth value
    it is true when either part is non-zero.
- `__real__`, `__imag__` (as values and as lvalues, `&__imag__ z`
  included), compound assignment, static and local initialisers work.
- GNU's integer complex types with `char`, `short`, `unsigned short`, `int`,
  `unsigned`, `long` and `long long` parts:
  - a `_Complex char` is 2 bytes, aligned on 1, and a `_Complex short` 4 bytes,
    aligned on 2; both are passed through a pointer and returned through
    `sret`, as clang does on wasm32 (`byval` and `sret({i8,i8})`);
  - two complex operands convert to the one whose parts rank higher (the
    unsigned one at equal rank) and with no integer promotion, so
    `_Complex char + _Complex char` is a `_Complex char` whose product wraps
    at 8 bits; a real integer operand is promoted first, so
    `_Complex char + char` and `_Complex short + unsigned short` are
    `_Complex int` (all probed with clang's `_Generic`);
  - the product is the textbook formula;
  - the quotient is `((ac+bd)/(c²+d²), (bc−ad)/(c²+d²))`, with signed or
    unsigned division.
  - Unlike the floating ones, a real operand is made complex first, as clang
    does: `(4e9 + 10i) / 3u` overflows differently otherwise (measured).
- `long double _Complex`: two binary128 parts, handled by address like a
  `long double`, with the same rules. Every operation is a compiler-rt
  routine: `__addtf3`, `__subtf3`, `__multf3` and `__divtf3` on parts,
  `__multc3` and `__divtc3` on whole values, and `__eqtf2` and `__netf2`.
  A static initialiser takes a real constant only.
- `__builtin_creall` and `__builtin_cimagl` load the part of a `long double`
  complex value, as clang does.
- `__builtin_conj`, `conjf`, `conjl`, `creal`, `crealf`, `cimag` and
  `cimagf`. cc/v4 did not declare them, which made them implicit `int`
  functions; a vendorcc patch declares them.
- Three typing defects of cc/v4 fixed by vendorcc patches (the third: the
  common type of a narrow complex and an operand of the same size panicked,
  `_Complex short + short`):
  - the usual arithmetic conversions lost the complex domain when the
    other operand's real type ranked higher (`long double` +
    `double _Complex` was `long double`, `double` + `float _Complex` was
    `double`, dropping the imaginary part; C11 6.3.1.8);
  - `2.0iL` was typed `_Complex long`, an integer complex type.
- Refused:
  - `_Complex signed char` and `_Complex unsigned char`, which the front end
    (cc/v4) does not type;
  - `*=` or `/=` of a scalar by a complex value, whose real part is not the
    scalar times the real part.

GNU vectors, `__attribute__((vector_size(N)))` (GCC manual, Vector
Extensions):

- A vector is `N` bytes of integer or floating elements, aligned on `N`,
  as clang aligns it. It is handled as an aggregate, an array of its
  elements: copied, stored and laid out as bytes.
- The attribute may follow the declarator (`typedef int V
  __attribute__((vector_size(16)))`) or sit among the declaration
  specifiers (`typedef int __attribute__((vector_size(16))) V`). In the
  second spelling cc/v4 applies it to a type that already carries it, and
  the vector was initialised as an array of vectors. The vendorcc patch
  takes the plain element type instead.
- BasicCABI.md leaves the ABI of vector types open ("not stable"). A vector
  is passed through a pointer, like a structure, and returned through
  `sret`, as clang returns it. clang passes one as a scalar per element; no
  code compiled by clang exchanges vectors with ours.
- Each operator applies element by element, in the element's type, without
  the integer promotions:
  - `+ - * / % & | ^ << >>` on two vectors, or on a vector and a scalar
    converted to the element type, on either side;
  - unary `+`, `-` (which flips the sign of `0.0` too) and `~`;
  - `== != < > <= >=` give a vector of signed integers as wide as the
    elements, `-1` where the relation holds and `0` elsewhere;
  - `op=`, and `v[i]` as a value and as an lvalue;
  - a cast between a vector and a vector or scalar of the same size keeps
    the bytes.
- Seven typing defects of cc/v4 fixed by vendorcc patches: a vector was
  aligned on its element; `v + 2` and `1 << v` were typed `int`; the integer
  promotions turned a vector of `short` into an `int`; `v[i]` was typed as
  the whole vector; a comparison of vectors was an `int`; and the
  initialisers of a vector were counted in bytes. Another patch applies a
  `mode` attribute on a vector to its element, which the `mode` patch had
  refused.
- A vector initialiser is a braced list of its elements, each converted to
  the element type, the unlisted ones zero: in a local, a static, as a
  compound literal, and as a leaf of an array or a structure. A static leaf
  of vector type must be such a compound literal of the same size; its list
  is laid out as an object of its own and copied (gcc torture `pr53645.c`
  and `pr53645-2.c`, whose `/` and `%` by a compound literal also run lane
  by lane). Anything else is refused as a non-constant initializer.
- Refused: a `long double` operand, a cast between sizes, and
  `__builtin_shuffle`.

W7 adds `goto`:

- A label is a block of the graph and a `goto` is an edge to it. The
  Ramsey structuring that handles loops and `switch` turns the edge into a
  `br`.
- A `goto` into a loop from outside makes the graph irreducible: the loop
  has more than one entry. As in LLVM's WebAssemblyFixIrreducibleControlFlow,
  each such loop gets a dispatch block.
  - Every edge to one of the loop's entries sets a label variable to that
    entry, then jumps to the dispatch block, which branches to it.
  - The dispatch block becomes the loop's single entry.
  - No code is copied, unlike node splitting (Ramsey, appendix A).
  - A function may need at most 64 such blocks. Past that it is refused, so
    a cell full of `goto`s cannot grow the module without bound.
- Still refused: GNU's block-local `__label__`.
- Labels as values (GNU `&&label`, `goto *p`):
  - wasm has no code addresses, so `&&label` is a number. It is distinct
    for each label whose address is taken, across the module, and never 0.
    It can go in static data, alone or as the difference of two labels.
  - `goto *p` stores `p` and jumps to the function's single dispatch block,
    which compares it with each of those numbers. A value that matches none
    of them traps. GCC leaves undefined a jump to a label of another
    function.
  - One dispatcher per function keeps the usual threaded interpreter
    reducible, because the dispatcher dominates every label it reaches.
    clang refuses some computed gotos on wasm32 (990208-1.c); we compile
    them.
- A block-scope variable-length array `T x[n]` (C11 6.7.6.2) is compiled as
  clang does for wasm32, with a stack save and restore on
  `__stack_pointer`:
  - At the declaration, `n * sizeof(T)` is computed in 32 bits and rounded
    up to 16. `__stack_pointer` is saved in a local, then moved down by that
    size, and its new value is the address of `x`. Frame objects are
    addressed from the frame's own base, so the move disturbs none of them,
    and a callee's frame lands below the array.
  - The array dies with its block (C11 6.2.4p7), and a loop that jumps back
    over the declaration makes a new one at each pass, so the storage is
    given back: at the end of the block, at a `break` or `continue` that
    leaves it, and at a `goto` that leaves it. C11 6.8.6.1p1 forbids a jump
    into the scope of a variable-length type, so the arrays live at a jump's
    target are a prefix of those live at the jump, and restoring
    `__stack_pointer` to the save of the first one that dies frees them all.
    A pre-pass over the function body lists the arrays in scope at each label.
  - Refused by name: a jump into the scope of one, a computed `goto` while
    one is live, one in a `for` declaration, one with a variable inner
    dimension (`int a[2][n]`; `int a[n][4]` compiles), one more
    aligned than 16, and one in a parenthesized declarator.
- Also refused: a function-scope `typedef` of a variable-length type,
  `sizeof` of one, a structure member of such a type, and the pointer
  forms listed above. cc/v4 folds such a size, which C computes at run
  time, into a constant.

- `__attribute__((alias("target")))` on a variable or a function
  ([GCC manual, Common Variable Attributes](https://gcc.gnu.org/onlinedocs/gcc/Common-Variable-Attributes.html#index-alias-variable-attribute),
  [Common Function Attributes](https://gcc.gnu.org/onlinedocs/gcc/Common-Function-Attributes.html#index-alias-function-attribute)):
  the alias is the same storage as its target, and a use of it is compiled
  as a use of the target. Refused by name: a target that is not defined in
  the unit, an alias of itself or of another alias (a chain or a cycle), a
  variable aliased to a function or the reverse, another type, and an alias
  that is itself defined. The alias is not a symbol of the object, so
  another unit cannot link to it.
- `__attribute__((aligned))` and `aligned()`, with no argument, ask for the
  largest alignment useful on the target ([GCC manual, Common Variable
  Attributes](https://gcc.gnu.org/onlinedocs/gcc/Common-Variable-Attributes.html#index-aligned-variable-attribute),
  [Common Type Attributes](https://gcc.gnu.org/onlinedocs/gcc/Common-Type-Attributes.html#index-aligned-type-attribute)):
  16 on wasm32 (`__BIGGEST_ALIGNMENT__`; clang 23.1.4 gives 16 for a
  variable, a typedef, a structure and a member). Every attribute that takes
  an argument (`aligned(,)`, `alias()`, `vector_size`, `visibility`, `mode`)
  is now an error when the argument is missing, never a panic
  (go-embedded-c/c#71, v0.8.0).

The generator refuses anything else with an `*Unsupported` error that names
the construct.

Five tests check the generator (`TestQuadABIAgainstClang`, which does for
`long double` parameters, results and varargs what `TestABIAgainstClang`
does for structures, is the fifth):

- `TestRandomExpressions` generates random programs without undefined
  behaviour. Each must exit exactly as clang's does: 60 programs in CI, 600
  checked locally. A deliberately miscompiled sign extension makes it
  fail.
- `TestABIAgainstClang` links our object with clang's, in both directions,
  and calls across them with every way of passing a structure and with
  variadic calls. A single-file comparison cannot catch an ABI that both
  sides get wrong in the same way; these mixed links do. Treating no
  structure as a singleton makes only the mixed links fail. So does
  misaligning a `long long` in the varargs buffer, on the side that is
  ours.
- `TestCorpusGCCTorture` counts what happens to each torture file. On
  2026-11-29, with calls without a prototype, calls with another number of
  arguments than parameters, other shapes of `main` and unnamed parameters,
  1702 files ran the same as under clang, 5 gained and none lost
  (`921007-1.c`, `alias-4.c`, `pr103209.c`, `pr67037.c`, `va-arg-2.c`);
  earlier the same day, with `__builtin_constant_p`, `choose_expr`, `bcopy`,
  `clrsb`, `creall`, `cimagl` and `types_compatible_p`, 1695 files ran the same as
  under clang, 5 gained and none lost (`bcp-1.c`,
  `builtin-types-compatible-p.c`, `builtins/complex-1.c`,
  `builtins/memmove.c`, `pr19449.c`; the gap is 18 of the 1713 files clang
  compiles); earlier the same day, with the static
  initialisation of a flexible array member, 1690
  files ran the same as under clang, 2 gained and none lost (`pr33382.c`,
  `20010924-1.c`; the gap is 20 of the 1713 files clang compiles); earlier
  the same day, with the `alias` attribute, 1688 files ran the same as under
  clang, 2 gained and none lost (`alias-2.c`, `alias-3.c`; the gap is 22 of
  the 1713 files clang compiles);
  the same day, with vector compound literals as initializers, 1686 files ran
  the same as under clang, 2 gained and none lost (`pr53645.c`,
  `pr53645-2.c`); the gap is 24 of the 1713 files clang compiles, and the
  3 known differences below are listed apart (before, the gap line was 29
  and counted them); 1684 with the `char` and `short` integer complex types,
  3 gained and none lost (`20041124-1.c`, `20041201-1.c`, `20050121-1.c`);
  2026-11-28, with `__builtin_classify_type` and `fmax`/`fmin`, 1681 files
  ran the same as under clang, 5 gained and none lost (`20040709-1.c`,
  `20040709-2.c`, `ieee/cdivchkd.c`, `ieee/cdivchkf.c`, `ieee/cdivchkld.c`);
  2026-11-23, with `__label__` local label declarations, 1676 files ran the
  same as under clang, 2 gained and none lost (`930406-1.c`, `980526-1.c`);
  2026-11-22, with wide string array initialisers, 1674 files ran the same
  as under clang, 2 gained and none lost (`wchar_t-1.c`, `widechar-2.c`);
  1672 the same day with variadic structures of one `char` or `short`, 3
  gained and none lost (`931004-4.c`,
  `931004-8.c`, `va-arg-22.c`); 1669 the same day with variable-length array
  parameters, 2 gained and none lost (`pr22061-1.c`, `pr22061-2.c`;
  1667 the same day with block-scope variable-length arrays, 5 gained and
  none lost, 1662 on 2026-11-21 with
  `__int128`, 12 gained and none lost, 1650 on 2026-11-20 with statement expressions whose
  value is a structure or a union and GNU casts to a union, 3
  gained and none lost, 1647 with the vector attribute among the
  declaration specifiers (`typedef int __attribute__((vector_size(16)))
  V`), 8 gained and none lost, 1639 with GNU vectors, 22
  gained and none lost, 1617 with `long double _Complex` and the complex
  builtins, 6 gained and none lost, 1611 with
  integer complex types and `__real__`/`__imag__` as lvalues, 6 gained and
  none lost, 1605 with `float` and `double _Complex`, 6 gained and none lost, 1599
  with `__func__`, 4 gained
  and none lost, 1595 with irreducible loops, 4 gained and none
  lost, 1591 with labels as values, 9 gained and
  none lost, 1582 with statement expressions, 5 gained
  and none lost, 1577 with `long long` bit-fields as narrow
  as `int`, 10 gained and none lost, 1567 with the Itanium
  bit-field layout, 12 gained and none lost, 1555 with the `mode` and `packed`
  attributes, eight gained and five lost to the then refusal of packed
  bit-fields, 1552 with the empty-template `asm` statements, 1502 with
  `long double`, 1477 with static member addresses and the floating-point builtins in
  static initializers, 1472 with the floating-point and byte builtins, 1440 with the computing builtins,
  1404 with function pointers, 1381 after W7, 1350 with compound literals,
  1327 with the library builtins, 1250 after W6, 1160 after W5, 1049 after
  W4d, 1005 after W4c, 952 after W4b, 762 after W4a, 454 after W3, 10 after
  W2). The test holds that count as a floor and logs the refusals by cause,
  with three files for each. `asm` statements, `__builtin_longjmp` and
  nested functions are now the most common. It also names each file clang
  refuses that we compile.
  - The files that ran the same are also listed, one per line, in
    `wasmgen/testdata/gcc-torture-same.txt`. The test fails for each listed
    file that stops running the same, and for each file that starts to run
    the same without being listed. `CORACLE_WRITE_SAME=1` rewrites the list.
    A count can rise while one file is lost: the builtins wave lost
    `pr22061-2.c` while it gained 37 others, and nothing failed. Checked
    this way, the floating-point and byte builtins gained 32 files and lost
    none, the static member addresses gained 5 and lost none, and `long
    double` gained 25 and lost none. The `long double` files that still do
    not count are refused by clang (`pr39228.c` uses `__builtin_isinfl`;
    `fp-cmp-4l.c` and `fp-cmp-8l.c` include a file from a directory clang
    is not given) or use `asm` or `__builtin_va_arg_pack`.
  - A refusal count mixes files we could gain with files clang refuses too.
    Most of the commonest causes above are of the second kind:
    `__builtin_longjmp`, nested functions and `__builtin_shuffle`. Point
    `CORACLE_ORACLE_REPORT` at a `coracle corpus --out` report of the same
    directory, and the test also logs each file clang compiles that does not
    run the same here, grouped by what happened to it. Measured 2026-11-20:
    74 of the 1713 files clang compiles. Nine were refused on an `lvalue`
    (mostly vector elements), five on a variable-length array, and eight on
    `__int128` parameters and file-scope objects. Measured 2026-11-22, with
    variable-length arrays: 46 of the 1713; with variable-length array
    parameters: 44; with variadic structures of one `char` or `short`: 41; with wide string
    array initialisers: 39; measured 2026-11-23, with `__label__` local label
    declarations: 37; measured 2026-11-28, with `__builtin_classify_type`
    and `fmax`/`fmin`: 32; measured 2026-11-29, with the `char` and `short`
    complex types: 29; with vector compound literals: 24, the three known
    differences no longer counted (27 counting them).
  - No other file differs. There are three known differences:
    - `shiftdi-2.c` comes from the oracle compiling with `-std=gnu89`,
      where a large decimal constant has another type (#20);
    - `return-addr.c` prints addresses of locals, which depend on the
      frame layout;
    - `20031003-1.c` converts an out-of-range `float` to `int`, which is
      undefined. We saturate, as the test expects; clang folds the
      constant to another value.
  - A known difference that disappears makes the test fail, so the list
    stays true.
- `FuzzCompile` checks that the generator never panics and that every
  object it emits is a valid module. `TestCompileSeeds` makes sure that
  each of its seeds still compiles; the fuzz target skips what is
  refused, so a seed that stopped compiling would be skipped without
  anyone noticing.

## Not yet

- csmith differential fuzzing (oracle against our kernel) comes with the code
  generator.
- The gcc `gcc.c-torture/compile` and `gcc.dg/torture` directories, and
  ccorpus2, are not run yet.
- The org landing page and the docs site wait for M4; this README is the only
  user-facing page at M0.

Licence: BSD 3-Clause (see `LICENSE`, and `NOTICE` for what is only run).
