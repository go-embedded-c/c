package wasmgen_test

import (
	"testing"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// builtinsProgram4: __builtin_constant_p of every kind of operand (clang
// folds it at -O0 in the front end: the optimiser the GCC manual speaks of
// does not run), __builtin_choose_expr as a value, an lvalue, an aggregate,
// a void expression and a constant, __builtin_types_compatible_p,
// __builtin_bcopy over overlapping ranges and a count of 0, and the three
// __builtin_clrsb.
const builtinsProgram4 = `#include <stdio.h>
#include <string.h>
int g; const int ci = 3; static const int sci = 4; enum { K = 5 }; int arr[4]; const char cs[] = "ab"; const char *cp = "x";
struct S { int a; } st = { 7 }, st2 = { 8 };
int f(void) { return 1; }
#define P(e) printf("%d", __builtin_constant_p(e))
int z = __builtin_choose_expr(!__builtin_constant_p(g), 3, 4);
static int zs = __builtin_choose_expr(sizeof(int) == 4, 11, 12);
char sz[__builtin_choose_expr(sizeof(long) == 4, 5, 6)];
float tc[__builtin_types_compatible_p(int, __typeof__(g))];
enum E1 { e1 }; enum E2 { e2 };
int calls;
int bump(void) { return ++calls; }
void show(const char *name, const unsigned char *b, int n) { int i; printf("%s=", name); for (i = 0; i < n; i++) printf("%02x", b[i]); printf("\n"); }
int main(void) {
	int l = 2; int ia = 1, ib = 2; volatile int v = 0;
	P(1); P(1.5); P(1.5f); P('a'); P(K); P(sizeof(int)); P(l); P(g); P(ci); P(sci); printf(" ");
	P(g++); P(f()); P(&g); P(arr); P(&arr[1]); P(arr + 1); P("hi"); P("hi" + 1); P("hi"[0]); P(cs); P(cp); printf(" ");
	P((char *)0); P((void *)8); P(0 ? l : 1); P(1 ? 2 : l); P(l * 0); P(l - l); P((1234 + 45) & ~7); P(-1); P(!1); printf(" ");
	P(1 && 2); P(l && 0); P(0 && l); P(1 || l); P((long long)3); P((float)1); P(1.0 / 3); P(__builtin_inf()); P(__builtin_nan("")); printf(" ");
	P(__builtin_constant_p(1)); P((1, 2)); P(&st); P(st.a); P(*"hi"); P(__alignof__(int)); P((_Bool)l); P((l, 1)); P(1 ? l : 2); P(v); printf(" ");
	P(1.0L); P(-1.5); P((char)300); P(2 * K); P(sizeof(arr) / sizeof(arr[0])); P(&arr[0] - &arr[0]); P((long)&g); P(1i); P(__builtin_expect(1, 1)); P(l = 3); printf("\n");
	P((char *)"hi"); P("hi" - 0); P(1 + "hi"); P("hi" + l); P(l + "hi"); P((char *)(8 + 0)); P((void *)(1 + l)); P((float)__builtin_inf()); P(__builtin_expect(__builtin_inf(), 1.0)); P(__builtin_expect(l, 1)); P(__builtin_expect(1, l)); P(__builtin_nan(cs)); P((long)__builtin_huge_val()); P((int)(char)(short)__builtin_nanf("")); P("hi" + 1 + 1); P(1 + (1 + "hi")); printf("\n");
	printf("%d %d %d\n", g, l, calls);
	/* choose_expr: the operand not chosen is not evaluated */
	printf("%d %d %d\n", __builtin_choose_expr(1, 10, bump()), __builtin_choose_expr(0, bump(), 20), calls);
	printf("%d %d %d\n", (int)sizeof(__builtin_choose_expr(1, 'a', 1.0)), (int)sizeof(__builtin_choose_expr(0, 'a', 1.0)), (int)sizeof(__builtin_choose_expr(1, (char)1, 1.0f)));
	ia = __builtin_choose_expr(1, ib, ia); ib = 9 + __builtin_choose_expr(0, ia, ib);
	{ struct S r = __builtin_choose_expr(1, st, st2), q = __builtin_choose_expr(0, st, st2); printf("%d %d %d %d %d %d\n", ia, ib, r.a, q.a, __builtin_choose_expr(1, st, st2).a, __builtin_choose_expr(0, st, st2).a); }
	__builtin_choose_expr(1, (void)puts("void chosen"), (void)puts("void not chosen"));
	printf("%d %d %d %d %d\n", z, zs, (int)sizeof(sz), (int)sizeof(tc), __builtin_choose_expr(__builtin_constant_p(ci), 1, 2) + __builtin_choose_expr(!!K, 100, 200));
	{ int *p = __builtin_choose_expr(1, &ia, &ib); const char *s = __builtin_choose_expr(0, "no", "yes"); printf("%d %s %d\n", *p, s, __builtin_choose_expr(1, ia, 0) ? 1 : 2); }
	/* types compatible */
	printf("%d%d%d%d%d%d%d%d%d%d%d\n", __builtin_types_compatible_p(int, const int), __builtin_types_compatible_p(int[5], int[]), __builtin_types_compatible_p(char *, const char *),
		__builtin_types_compatible_p(long double, double), __builtin_types_compatible_p(char, int), __builtin_types_compatible_p(char *, char **), __builtin_types_compatible_p(__typeof__(g), int),
		__builtin_types_compatible_p(enum E1, enum E2), __builtin_types_compatible_p(struct S, struct S), __builtin_types_compatible_p(unsigned, int), __builtin_types_compatible_p(void (*)(void), void (*)()));
	/* bcopy */
	{
		unsigned char b[12] = { 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12 }; unsigned char c[12];
		__builtin_bcopy(b, b + 2, 6); show("fwd", b, 12);
		memcpy(b, "\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c", 12);
		__builtin_bcopy(b + 3, b, 8); show("bwd", b, 12);
		memset(c, 0, 12); __builtin_bcopy(b, c, 0); show("zero", c, 12);
		{ unsigned char *s = b, *d = c; unsigned n = 3; __builtin_bcopy(s++, d++, n++); printf("%d %d %u ", (int)(s - b), (int)(d - c), n); show("args", c, 6); }
		__builtin_bcopy("ABCDE", c + 4, 1); show("lit", c, 8);
	}
	/* clrsb */
	{
		int iv[] = { 0, -1, 1, -2, 2, 3, 0x40000000, 0x3fffffff, 0x7fffffff, -0x7fffffff - 1, -0x40000000, -0x40000001, 255, -256 };
		long long lv[] = { 0, -1, 1, -2, 0x4000000000000000LL, 0x3fffffffffffffffLL, 0x7fffffffffffffffLL, -0x7fffffffffffffffLL - 1, 0x100000000LL, -0x100000000LL, 0x7fffffff };
		unsigned uv = 0x80000000u, uw = 0xffffffffu; signed char sc = -1; unsigned char uc = 255; long lg = -5;
		int i; for (i = 0; i < 14; i++) printf("%d,%d ", __builtin_clrsb(iv[i]), __builtin_clrsbl(iv[i]));
		printf("\n");
		for (i = 0; i < 11; i++) printf("%d ", __builtin_clrsbll(lv[i]));
		printf("\n%d %d %d %d %d %d %d %d\n", __builtin_clrsb(uv), __builtin_clrsb(uw), __builtin_clrsb(sc), __builtin_clrsb(uc), __builtin_clrsbl(lg), __builtin_clrsbll(-1), __builtin_clrsbll(uw), __builtin_clrsb(0));
	}
	return 0;
}
`

// builtinsProgram5: __builtin_creall and __builtin_cimagl of a long double
// _Complex, of a real long double, of a double complex and of a constant.
const builtinsProgram5 = `#include <stdio.h>
int main(void) {
	long double _Complex gz = 3.5L + 4.25iL;
	volatile long double _Complex z = 1.5L + 2.5iL;
	_Complex double dz = 6.5 + 7.5i; _Complex float fz = 8.5f + 9.5fi; long double r = -2.25L; int n = 3;
	printf("%La %La\n", __builtin_creall(z), __builtin_cimagl(z));
	printf("%La %La\n", __builtin_creall(gz), __builtin_cimagl(gz));
	printf("%La %La %La %La\n", __builtin_creall(dz), __builtin_cimagl(dz), __builtin_creall(fz), __builtin_cimagl(fz));
	printf("%La %La %La %La\n", __builtin_creall(r), __builtin_cimagl(r), __builtin_creall(n), __builtin_cimagl(n));
	printf("%La %La %La %La\n", __builtin_creall(1.0L + 2.0iL), __builtin_cimagl(1.0L + 2.0iL), __builtin_creall(__builtin_conjl(z)), __builtin_cimagl(__builtin_conjl(z)));
	{ long double a = __builtin_creall(z) + __builtin_cimagl(z); long double b = __builtin_cimagl(gz); printf("%La %La %d\n", a, b, __builtin_creall(z) < __builtin_cimagl(z)); }
	return 0;
}
`

// builtinsProgram6: __builtin_constant_p of operands that cc/v4 does not
// fold (they hold a call of an impure builtin), so that the generator decides:
// null pointer constants, a string literal plus or minus zero, the same under
// a cast, a nan of a cast string, and casts nested deeper than any guard.
// Functions with the names of the builtins without their prefix are the
// program's own. A compound literal and an index under a postfix operator.
const builtinsProgram6 = `int printf(const char *, ...);
static int clrsb(int x) { return x * 2; }
static int constant_p(int x) { return x + 1; }
static int choose_expr(int a, int b, int c) { return a * 100 + b * 10 + c; }
static int id(void) { return 1; }
struct S { int a; };
#define C2(e) (double)(float)(e)
int main(void) {
	int arr[3] = { 4, 5, 6 }, l = 1; char buf[4] = "abc"; int (*fp)(void) = id;
	printf("%d %d %d\n", clrsb(21), constant_p(41), choose_expr(1, 2, 3));
	printf("%d%d%d%d%d%d\n", __builtin_constant_p((char *)__builtin_expect(0, 1)), __builtin_constant_p((char *)__builtin_expect(8, 1)),
		__builtin_constant_p("hi" + __builtin_expect(0, 1)), __builtin_constant_p("hi" - __builtin_expect(0, 1)),
		__builtin_constant_p("hi" + __builtin_expect(1, 1)), __builtin_constant_p((const char *)("hi" + __builtin_expect(0, 1))));
	printf("%d%d%d\n", __builtin_constant_p(__builtin_nan((const char *)"")), __builtin_constant_p(__builtin_nan("")),
		__builtin_constant_p(C2(C2(C2(C2(C2(C2(__builtin_inf()))))))));
	printf("%d%d%d\n", __builtin_constant_p(((struct S){ l++ }).a), __builtin_constant_p(fp()), __builtin_constant_p(__builtin_nan(buf + 1)));
	printf("%d %d %d %d\n", ((struct S){ 3 }).a, arr[1], *&(int){ 7 }, __builtin_choose_expr(1, arr, arr)[2]);
	return 0;
}
`

// builtinMalformed: the builtins of this file with the wrong number or kind of
// arguments. Each is refused, by the front end or the generator, and none
// panics; they are seeds of FuzzCompile.
var builtinMalformed = []string{
	"int main(void) { return __builtin_constant_p(); }",
	"int main(void) { return __builtin_constant_p(1, 2); }",
	"int main(int a) { return __builtin_choose_expr(a, 1, 2); }",
	"int main(void) { return __builtin_choose_expr(1, 2); }",
	"int main(void) { char b[2]; __builtin_bcopy(b, b); return 0; }",
	"int main(void) { char b[2]; __builtin_bcopy(b, b, 1, 2); return 0; }",
	"int main(void) { char b[2]; __builtin_bcopy(1.5, b, 1); return 0; }",
	"int main(void) { return __builtin_choose_expr(); }",
	"int main(void) { __builtin_choose_expr(1, 2, 3) = 4; return 0; }",
	"int main(void) { return __builtin_types_compatible_p(int); }",
	"int main(void) { return __builtin_types_compatible_p(); }",
	"int main(void) { char a[2]; __builtin_bcopy(a, a); return 0; }",
	"int main(void) { __builtin_bcopy(); return 0; }",
	"int main(void) { char a[2]; __builtin_bcopy(1.5, a, 1); return 0; }",
	"int main(void) { return __builtin_clrsb(); }",
	"int main(void) { return __builtin_clrsb(1, 2); }",
	"int main(void) { return __builtin_clrsbll(); }",
	"int main(void) { return __builtin_creall(); }",
	"int main(void) { return __builtin_creall(1, 2); }",
	"int main(void) { return __builtin_cimagl(\"s\"); }",
	// A refusal inside an operand is the builtin's own.
	"int main(void) { return __builtin_clrsb(1.5); }",
	"int main(void) { return __builtin_clrsb(\"s\"); }",
	"int main(void) { return __builtin_clrsb(__builtin_clrsb(1.5)); }",
	"int main(void) { return __builtin_choose_expr(1, __builtin_clrsb(1.5), 3); }",
	"int main(void) { return __builtin_choose_expr(0, 3, __builtin_clrsb(1.5)); }",
	"int main(void) { __builtin_choose_expr(1, (void)__builtin_bcopy(1.5, 0, 1), 3); return 0; }",
	"int main(void) { char b[2]; __builtin_bcopy(b, b, __builtin_clrsb(1.5)); return 0; }",
	"int main(void) { char b[2]; __builtin_bcopy(b, __builtin_clrsb(1.5), 1); return 0; }",
	"int main(void) { return __builtin_creall(__builtin_clrsb(1.5)); }",
	"int main(void) { return __builtin_cimagl(__builtin_clrsb(1.5)); }",
}

func TestBuiltinMalformedRefused(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range builtinMalformed {
		ast, err := front.Translate("t.c", []byte(s))
		if err == nil {
			_, err = wasmgen.Compile(ast, "t.c")
		}
		if err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}
