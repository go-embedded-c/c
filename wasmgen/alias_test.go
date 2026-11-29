package wasmgen_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// aliasPrograms exit as clang's do: an alias is the same storage as its
// target (GCC manual, Common Variable Attributes, "alias"), not a copy.
var aliasPrograms = []string{
	// gcc.c-torture/execute/alias-2.c: an array.
	"int a[10] = {}; extern int b[10] __attribute__ ((alias(\"a\"))); int off;\n" +
		"int main(void) { b[off] = 1; a[off] = 2; if (b[off] != 2) __builtin_abort (); return 0; }",
	// alias-3.c: a static target, written through the alias in a noinline
	// function.
	"static int a = 0; extern int b __attribute__ ((alias(\"a\")));\n" +
		"__attribute__ ((noinline)) static void inc(void) { b++; }\n" +
		"int main(void) { a = 0; inc (); if (a != 1) __builtin_abort (); return 0; }",
	// alias-4.c: the addresses are equal, and the writes meet.
	"int a = 1; extern int b __attribute__ ((alias (\"a\"))); int c = 1; extern int d __attribute__ ((alias (\"c\")));\n" +
		"int main (int argc, char **v) { int *p; int *q; if (argc) p = &a, q = &b; else p = &c, q = &d; *p = 1; *q = 2; if (*p == 1) __builtin_abort (); return 0; }",
	// The target is defined after the alias, and the value comes out.
	"extern int b __attribute__ ((alias (\"a\"))); int f(void) { return b + 1; } int a = 41; int main(void) { b += 1; return f(); }",
	// __alias__, a pointer, and the address compared.
	"static long a = 5; extern long b __attribute__ ((__alias__ (\"a\"))); long *p = &b; int main(void) { *p += 2; return (&a == &b) * 10 + (int)a; }",
	// A function.
	"int g(int x) { return x * 3; } int f(int) __attribute__ ((alias (\"g\"))); int (*fp)(int) = f; int main(void) { return f(4) + fp(1); }",
}

func TestAliasAgainstClang(t *testing.T) {
	h := newHarness(t)
	for _, src := range aliasPrograms {
		h.check(src)
	}
}

// aliasRefusals are each an error, never a panic or a hang: the target
// name is untrusted text.
var aliasRefusals = []struct{ src, want string }{
	// An unknown target.
	{"extern int b __attribute__ ((alias (\"nope\"))); int main(void) { return b; }", "not defined in this unit"},
	// An alias of itself.
	{"extern int b __attribute__ ((alias (\"b\"))); int main(void) { return b; }", "of itself"},
	// A chain, and a cycle.
	{"int a; extern int b __attribute__ ((alias (\"a\"))); extern int c __attribute__ ((alias (\"b\"))); int main(void) { return c; }", "of the alias"},
	{"extern int b __attribute__ ((alias (\"c\"))); extern int c __attribute__ ((alias (\"b\"))); int main(void) { return c; }", "of the alias"},
	// Another type.
	{"int a; extern long b __attribute__ ((alias (\"a\"))); int main(void) { return b; }", "another type"},
	{"int a[2]; extern int b[3] __attribute__ ((alias (\"a\"))); int main(void) { return b[0]; }", "another type"},
	// A function of a variable, and a variable of a function.
	{"int a; int f(void) __attribute__ ((alias (\"a\"))); int main(void) { return f(); }", "another kind"},
	{"int g(void) { return 1; } extern int b __attribute__ ((alias (\"g\"))); int main(void) { return b; }", "another kind"},
	// An alias that is defined, and one declared extern but initialised.
	{"int a; int b __attribute__ ((alias (\"a\"))); int main(void) { return b; }", "also defined"},
	{"int a; extern int b __attribute__ ((alias (\"a\"))) = 1; int main(void) { return b; }", "also defined"},
	// An alias that is unused is refused too.
	{"extern int b __attribute__ ((alias (\"a\"))); int main(void) { return 0; }", "not defined in this unit"},
	// A target that is only declared.
	{"extern int a; extern int b __attribute__ ((alias (\"a\"))); int main(void) { return b; }", "not defined in this unit"},
}

func TestAliasRefusals(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range aliasRefusals {
		ast, err := front.Translate("t.c", []byte(r.src))
		if err != nil {
			t.Errorf("%q: the front end refused it, which leaves the generator unexercised: %v", r.src, err)
			continue
		}
		_, err = wasmgen.Compile(ast, "t.c")
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%q: %v, want a refusal that says %q", r.src, err, r.want)
		}
	}
	// A typedef is no alias: the attribute on a type name is ignored.
	ast, err := front.Translate("t.c", []byte("typedef int T __attribute__ ((alias (\"a\"))); int main(void) { T x = 1; return x - 1; }"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wasmgen.Compile(ast, "t.c"); err != nil {
		t.Errorf("typedef with an alias attribute: %v", err)
	}
}
