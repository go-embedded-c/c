package wasmgen_test

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// gnuPrograms exit as clang's do: the conditional with its middle operand
// omitted, and case ranges (GCC manual, Conditionals and Case Ranges).
// `x ?: y` is `x ? x : y` with x evaluated once, of the type of that
// expression.
var gnuPrograms = []string{
	// gcc.c-torture/execute/pr34154.c: an unsigned long long range.
	"int foo(unsigned long long aLL) { switch (aLL) { case 1000000000000000000ULL ... 9999999999999999999ULL: return 19; default: return 20; } }\n" +
		"int main(void) { unsigned long long a = 1000000000000000000ULL; return foo(a) * 10 + foo(a - 1) + foo(9999999999999999999ULL) * 2 + foo(10000000000000000000ULL); }",
	// pr68249.c: the omitted operand is an || expression.
	"int b, c, k, m, g; int main(void) { for (k = 3; k; k--) { m = b || c < 0 || c > 1 ? : c; g = m ?: k; } return m * 10 + g; }",
	// x is evaluated once: a call, a ++, an assignment, a volatile object.
	"int n; int f(int v) { n++; return v; } int main(void) { int a = f(5) ?: 9; int b = f(0) ?: f(7); return a * 100 + b * 10 + n; }",
	"int main(void) { int i = 0, a[4] = {0, 3, 0, 4}, r = 0; r += a[i++] ?: 10; r += a[i++] ?: 20; r += a[i++] ?: 30; return r * 10 + i; }",
	"int main(void) { int x = 0, y = 5; int r = (x = x + 2) ?: y; return r * 10 + x; }",
	"volatile int v = 3; int main(void) { int a = v ?: 7; v = 0; int b = v ?: 7; return a * 10 + b; }",
	// the type is that of x ? x : y
	"int main(void) { int x = -1; long long r = x ?: 0u; return r == 4294967295LL; }",
	"int main(void) { char c = 0; long long r = c ?: 5LL; unsigned char u = 200; short s = u ?: -1; return (int)r * 1000 + s; }",
	"int main(void) { double d = 0.0, n = __builtin_nan(\"\"); double a = d ?: 2.5, b = n ?: 1.0; float f = 0; float g = f ?: 1.5f; return (int)(a * 10) + (b != b) * 100 + (int)(g * 4) * 1000; }",
	"int main(void) { char *p = 0, *q = \"x\"; char *a = p ?: q, *b = q ?: p; int i = 5; int *ip = &i; return (a == q) + (b == q) * 2 + (*(ip ?: &i) == 5) * 4; }",
	"int main(void) { int i = 0; i = i ?: 4; i = i ?: 9; return i; }",
	// nested, and a statement expression as x
	"int main(void) { int a = 0, b = 0, c = 6; return (a ?: b ?: c) + (a ?: (b ?: c)) * 10 + ((a ?: b) ?: c) * 100; }",
	"int main(void) { int a = ({ int t = 0; t; }) ?: ({ 9; }); int b = ({ 4; }) ?: 8; return a * 10 + b; }",
	// the values the enclosing expression pushed stay below
	"int s(int a, int b, int c) { return a * 100 + b * 10 + c; } int main(void) { int z = 0, w = 3; return s(1, z ?: 2, w ?: 9) + s(1 + (z ?: 2), 0, 0) * 2; }",
	// as a statement, in a loop, in a condition
	"int n; int f(void) { return ++n; } int main(void) { int i; for (i = 0; i < 4; i++) f() ?: f(); int k = 0; while (k ?: 1) { if (k++ > 2) break; } if (n ?: 0) return n * 10 + k; return 99; }",
	// constants
	"int g = 5 ?: 3; int h = 0 ?: 4; static int s = 7 ?: 1; int main(void) { return g * 100 + h * 10 + s + (sizeof(char[3 ?: 9]) == 3); }",
	"enum { A = 2 ?: 5, B = 0 ?: 6 }; int main(void) { int a[A + B]; return sizeof a / sizeof a[0]; }",
	// long double, __int128, complex
	"int main(void) { long double l = 0, m = 2.5L; long double a = l ?: 3.5L, b = m ?: 1; int i = 3; long double c = i ?: 1.5L; return (int)(a * 2) + (int)(b * 2) * 10 + (int)c * 100; }",
	"long double d = 1.25L; int calls; long double f(void) { calls++; return d; } int main(void) { long double r = f() ?: 9; return (int)(r * 4) * 10 + calls; }",
	"int main(void) { __int128 x = 0, y = (__int128)1 << 100; __int128 a = x ?: 7, b = y ?: 8; int i = 5; __int128 c = i ?: y; return (int)a + (int)(b >> 99) * 10 + (int)c * 100; }",
	"__int128 v; int calls; __int128 f(void) { calls++; return v; } int main(void) { v = 6; __int128 r = f() ?: 1; return (int)r * 10 + calls; }",
	"int main(void) { int i = 0, j = 4; double _Complex z = i ?: 2.0i; double _Complex w = j ?: 2.0i; return (int)__imag__ z * 10 + (int)__real__ w; }",
	// case ranges: negative bounds, a gap, fallthrough in and out
	"int f(int x) { switch (x) { case -5 ... -1: return 1; case 0 ... 3: x++; case 4: return x * 2; case 10 ... 20: return 3; case 30: return 4; default: return 5; } }\n" +
		"int main(void) { int i, h = 0; for (i = -10; i <= 35; i++) h = h * 7 + f(i); return h & 0x7fff; }",
	"int f(char c) { switch (c) { case 'a' ... 'z': return 1; case 'A' ... 'Z': return 2; case '0' ... '9': return 3; } return 0; } int main(void) { return f('q') + f('Q') * 10 + f('5') * 100 + f('!') * 1000; }",
	"int f(unsigned x) { switch (x) { case 0 ... 0xfffffffe: return 1; default: return 2; } } int main(void) { return f(0) + f(5) * 10 + f(0xfffffffe) * 100 + f(0xffffffff) * 1000; }",
	"int f(unsigned x) { switch (x) { case 0 ... 9: return 1; case 0x80000000 ... 0xffffffff: return 2; } return 3; } int main(void) { return f(0) + f(10) * 10 + f(0x7fffffff) * 100 + f(0x80000000) * 1000 + f(0xffffffff) * 10000; }",
	"int f(unsigned long long x) { switch (x) { case 0 ... 0x7fffffffffffffffULL: return 1; case 0x8000000000000000ULL ... 0xffffffffffffffffULL: return 2; } return 3; } int main(void) { return f(0) + f(0x7fffffffffffffffULL) * 10 + f(0x8000000000000000ULL) * 100 + f(~0ULL) * 1000; }",
	"int f(long long x) { switch (x) { case -0x7fffffffffffffffLL - 1 ... -1: return 1; case 0 ... 0x7fffffffffffffffLL: return 2; } return 3; } int main(void) { return f(0) + f(-1) * 10 + f(-0x7fffffffffffffffLL - 1) * 100 + f(0x7fffffffffffffffLL) * 1000; }",
	"int f(long long x) { switch (x) { case 0x100000000LL ... 0x1ffffffffLL: return 1; case 5: return 2; default: return 3; } } int main(void) { return f(0x100000000LL) + f(0x1ffffffffLL) * 10 + f(0x200000000LL) * 100 + f(0xffffffffLL) * 1000 + f(5) * 10000; }",
	// a range of one value, and of two
	"int f(int x) { switch (x) { case 3 ... 3: return 1; case 4 ... 5: return 2; } return 0; } int main(void) { return f(2) + f(3) * 10 + f(4) * 100 + f(5) * 1000 + f(6); }",
	// an empty range matches nothing, and conflicts with nothing
	"int f(int x) { switch (x) { case 5 ... 3: return 1; case 4: return 2; case 9 ... 1: return 3; default: return 4; } } int main(void) { return f(3) + f(4) * 10 + f(5) * 100 + f(2) * 1000; }",
	"int f(unsigned x) { switch (x) { case 0xfffffff0u ... 5u: return 1; default: return 2; } } int main(void) { return f(0) + f(0xfffffff5) * 10; }",
	// the bounds are converted to the type of the controlling expression
	"int f(int x) { switch (x) { case 0 ... 0xffffffff: return 1; default: return 2; } } int main(void) { return f(0) + f(-1) * 10 + f(7) * 100; }",
	"int f(signed char x) { switch (x) { case -3 ... 3: return 1; case 100 ... 127: return 2; } return 3; } int main(void) { return f(-3) + f(3) * 10 + f(4) * 100 + f(127) * 1000; }",
	"int f(unsigned char x) { switch (x) { case 250 ... 255: return 1; case 0 ... 1: return 2; } return 3; } int main(void) { return f(255) + f(250) * 10 + f(249) * 100 + f(1) * 1000 + f(0); }",
	// a range with a body that falls through, a nested switch, a loop
	"int f(int x, int y) { int r = 0; switch (x) { case 1 ... 4: switch (y) { case 1 ... 2: r += 1; case 3: r += 10; break; default: r += 100; } case 5: r += 1000; break; case 6 ... 9: r = 7; } return r; }\n" +
		"int main(void) { int i, j, h = 0; for (i = 0; i < 11; i++) for (j = 0; j < 5; j++) h = (h * 31 + f(i, j)) & 0xffff; return h & 0x7f; }",
	"int main(void) { int i, n = 0; for (i = 0; i < 50; i++) switch (i) { case 0 ... 9: n += 1; break; case 10 ... 19: continue; case 20 ... 49: n += 2; } return n; }",
	// a constant expression as a bound
	"enum { LO = 2, HI = LO * 3 }; int f(int x) { switch (x) { case LO ... HI - 1: return 1; case HI ... HI + 2: return 2; } return 0; } int main(void) { return f(1) + f(2) * 10 + f(5) * 100 + f(6) * 1000 + f(9) * 10000; }",
	// both extensions
	"int f(int x) { switch (x ?: 7) { case 1 ... 3: return 1; case 7: return 2; } return 0; } int main(void) { return f(0) * 10 + f(2) + f(9) * 100; }",
}

func TestGNUSyntaxAgainstClang(t *testing.T) {
	h := newHarness(t)
	for _, src := range gnuPrograms {
		h.check(src)
	}
	// The control: the harness sees a difference.
	a, err := h.ours("int main(void) { int x = 0; return x ?: 3; }")
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.theirs("int main(void) { int x = 0; return x ?: 4; }")
	if err != nil {
		t.Fatal(err)
	}
	if same(a, b) {
		t.Error("the control programs exit alike")
	}
}

// gnuInvalid are rejected by clang and by GCC: two case labels of the same
// value. clang's diagnostic is "duplicate case value".
var gnuInvalid = []string{
	"int f(int x) { switch (x) { case 1: return 1; case 1: return 2; } return 0; }",
	"int f(int x) { switch (x) { case 1 ... 5: return 1; case 3: return 2; } return 0; }",
	"int f(int x) { switch (x) { case 3: return 2; case 1 ... 5: return 1; } return 0; }",
	"int f(int x) { switch (x) { case 1 ... 5: return 1; case 5 ... 9: return 2; } return 0; }",
	"int f(int x) { switch (x) { case 1 ... 5: return 1; case 0 ... 9: return 2; } return 0; }",
	"int f(int x) { switch (x) { case 1 ... 5: return 1; case 2 ... 3: return 2; } return 0; }",
	"int f(unsigned long long x) { switch (x) { case 0 ... 0xffffffffffffffffULL: return 1; case 0xffffffffffffffffULL: return 2; } return 0; }",
	"int f(long long x) { switch (x) { case -9 ... -1: return 1; case -5: return 2; } return 0; }",
	"int f(unsigned x) { switch (x) { case 0 ... 0xfffffffe: return 1; case 7: return 2; } return 0; }",
	// 0xffffffff converts to -1 in an int switch, where it is a duplicate of -1
	"int f(int x) { switch (x) { case 0xffffffff: return 1; case -1: return 2; } return 0; }",
}

func TestGNUSyntaxInvalid(t *testing.T) {
	h := newHarness(t)
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range gnuInvalid {
		src += " int main(void) { return 0; }"
		_, err := h.theirs(src)
		if err == nil {
			t.Errorf("%q: clang accepts it", src)
		}
		_, err = compile(t, front, src)
		var inv *wasmgen.Invalid
		if !errors.As(err, &inv) || inv.What != "duplicate case value" || !strings.HasPrefix(inv.Pos, "t.c:1:") {
			t.Errorf("%q: %v, want duplicate case value", src, err)
		}
	}
}

// TestGNUSyntaxInvalidSeeds: every invalid program is a FuzzCompile seed that
// reaches the generator, as the front end accepts it.
func TestGNUSyntaxInvalidSeeds(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range gnuInvalid {
		if _, err := front.Translate("t.c", []byte(src)); err != nil {
			t.Errorf("%q: front end: %v", src, err)
		}
	}
}

// TestCaseRangeBounded: a range costs the same whatever its width, and a
// switch of many ranges is checked in O(n log n): the source is untrusted.
func TestCaseRangeBounded(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	var many strings.Builder
	many.WriteString("int f(unsigned long long x) { switch (x) {\n")
	for i := range 20000 {
		fmt.Fprintf(&many, "case %dULL ... %dULL: return %d;\n", i*3, i*3+1, i&7)
	}
	many.WriteString("} return 9; } int main(void) { return f(2); }")
	for name, src := range map[string]string{
		"0 ... 2^32-1":   "int f(unsigned x) { switch (x) { case 0 ... 0xffffffff: return 1; } return 0; } int main(void) { return f(5); }",
		"0 ... 2^64-1":   "int f(unsigned long long x) { switch (x) { case 0 ... 0xffffffffffffffffULL: return 1; } return 0; } int main(void) { return f(5); }",
		"-2^63 ... 2^63": "int f(long long x) { switch (x) { case -0x7fffffffffffffffLL - 1 ... 0x7fffffffffffffffLL: return 1; } return 0; } int main(void) { return f(5); }",
		"20000 ranges":   many.String(),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		obj, err := compile(t, front, src)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if took > 5*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 512<<20 {
			t.Errorf("%s: allocated %d MiB", name, alloc>>20)
		}
		if len(obj) > 4<<20 {
			t.Errorf("%s: %d bytes of object", name, len(obj))
		}
	}
	// The small ones are small: the object does not grow with the range.
	narrow, err := compile(t, front, "int f(unsigned long long x) { switch (x) { case 1 ... 2: return 1; } return 0; } int main(void) { return f(5); }")
	if err != nil {
		t.Fatal(err)
	}
	wide, err := compile(t, front, "int f(unsigned long long x) { switch (x) { case 0 ... 0xffffffffffffffffULL: return 1; } return 0; } int main(void) { return f(5); }")
	if err != nil {
		t.Fatal(err)
	}
	if d := len(wide) - len(narrow); d > 16 || d < -16 {
		t.Errorf("a range of 2^64 values is %d bytes from one of 2: the lowering depends on the width", d)
	}
}

// TestElvisReadsOnce: a volatile object that is x of `x ?: y` is read once;
// the control, `x ? x : y`, reads it twice, so that the count means
// something. The i32.load of a global is 0x28 0x02 0x00.
func TestElvisReadsOnce(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	loads := func(expr string) int {
		obj, err := compile(t, front, "volatile int v; int f(int y) { return "+expr+"; } int main(void) { return 0; }")
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		return bytes.Count(obj, []byte{0x28, 0x02, 0x00})
	}
	if n := loads("v ?: y"); n != 1 {
		t.Errorf("v ?: y reads v %d times", n)
	}
	if n := loads("v ? v : y"); n != 2 {
		t.Errorf("v ? v : y reads v %d times (the control expects 2)", n)
	}
	if n := loads("(v ?: y) + (v ?: y)"); n != 2 {
		t.Errorf("two uses read v %d times", n)
	}
}

// gnuRefused: x of a type the generator does not keep in a local or a frame
// slot is refused, and named.
var gnuRefused = []struct{ src, what string }{
	{"int main(void) { double _Complex z = 1.0i; double _Complex r = z ?: 2; return (int)__real__ r; }", "?: without a middle operand on a _Complex double"},
	{"int main(void) { long double _Complex z = 1.0iL; long double _Complex r = z ?: 2; return (int)__real__ r; }", "?: without a middle operand on a _Complex long double"},
	// x itself is refused: the refusal of x comes out, from either way of
	// keeping it (a builtin that is not implemented yet stands for any refusal)
	{"int f(int a) { return __builtin_parity(a) ?: 2; } int main(void) { return f(3); }", "builtin __builtin_parity"},
	{"int g; void f(int a) { __builtin_parity(a) ?: g++; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"int g; void f(int a, int c) { c ? __builtin_parity(a) : g++; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"__int128 f(int a) { return (__int128)__builtin_parity(a) ?: 2; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"long double f(int a, int c) { return c ? (long double)__builtin_parity(a) : 2; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"double _Complex f(int a, int c, double _Complex z) { return c ? (double _Complex)__builtin_parity(a) : z; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"long double _Complex f(int a, int c, long double _Complex z) { return c ? (long double _Complex)__builtin_parity(a) : z; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"struct S { int a; }; struct S f(int a, int c, struct S t) { return c ? (struct S){__builtin_parity(a)} : t; } int main(void) { return 0; }", "builtin __builtin_parity"},
	{"long double f(int a) { return (long double)__builtin_parity(a) ?: 2; } int main(void) { return (int)f(3); }", "builtin __builtin_parity"},
}

func TestGNUSyntaxRefused(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range gnuRefused {
		_, err := compile(t, front, r.src)
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || u.What != r.what {
			t.Errorf("%q: %v, want unsupported %q", r.src, err, r.what)
		}
	}
}
