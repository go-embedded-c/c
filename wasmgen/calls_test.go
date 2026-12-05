package wasmgen_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// callsRefusals are the calls with another number of arguments than
// parameters (C17 6.5.2.2p6: undefined) that the generator refuses rather
// than guess, and they feed the fuzz target.
const fitRefused = "call whose arguments do not fit the parameters of a function defined here"

var callsRefusals = []struct{ src, what string }{
	{"int f(); int main(void) { return f(1) + f(1, 2); }", "calls of a function declared without a prototype with different arguments"},
	{"int f(); int main(void) { return f() + f(1); }", "calls of a function declared without a prototype with different arguments"},
	{"int f(); int main(void) { return f(1) + f(1.5); }", "calls of a function declared without a prototype with different arguments"},
	{"int y(a, b) double a; int b; { return b; } int main(void) { return y(1); }", fitRefused},
	{"int y(a, b) int a; int b; { return b; } int main(void) { return y(1.5); }", fitRefused},
	{"struct S { int a[3]; }; int y(a) struct S a; { return a.a[0]; } int main(void) { return y(); }", fitRefused},
	{"struct S { int a[3]; }; int y(a) int a; { return a; } int main(void) { struct S s; return y(s, 1); }", fitRefused},
	{"void exit(); int main(void) { exit(1, 2); return 0; }", "call with a different number of arguments than parameters"},
	{"int main(void) { return strcmp(\"a\"); }", "call with a different number of arguments than parameters"},
	{"struct S; struct S f(); int main(void) { f(1); return 0; }", "result of type struct S {}"},
	{"struct S; struct S (*p)(); int main(void) { p(1); return 0; }", "result of type struct S {}"},
	{"void g(void); int f(); int main(void) { return f(g()); }", "argument of type void in a call without a prototype"},
	{"void g(void); int (*p)(); int main(void) { return p(g()); }", "argument of type void in a call without a prototype"},
	{"int y(a, b) long double a; int b; { return b; } int main(void) { return y(1.0L); }", fitRefused},
}

// callsPrograms are calls without a prototype that compile: the seeds of the
// fuzz target for the argument fitting.
var callsPrograms = []string{
	"int y(a, b, c) int a, b, c; { return a + b + c; } int main() { return y() + y(1) + y(1, 2) + y(1, 2, 3, 4, 5, 6, 7, 8, 9); }",
	"x() { return 1; } int main() { int (*p)() = x; return x(1, 2.5, 3LL, \"s\") + p(1) + p(); }",
	"int (*p)(); int main() { return p(1, 2.5f, 3.5L, 'c', (short)4, (_Bool)1); }",
	"struct S { int a, b; long long c; }; int (*p)(); int main() { struct S s = {1, 2, 3}; return p(s, s, 1); }",
	"int a[2]; int (*p)(); int main() { return p(a, &a, main); }",
	"extern long f(); extern void g(); int main() { g(1); return f(2, 3.5) + (int)f(2, 3.5); }",
	"extern long f(); int main() { return f(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20) + f(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20); }",
	"int main() { return undeclared(1, 2.5, \"x\"); }",
	"void strlen(); static int memcmp(){return 0;} int main(void) { strlen(\"a\"); return __builtin_memcmp(\"a\", \"a\", 1) + __builtin_strlen(\"abc\"); }",
	"int f(int, struct S { int a; } *, ...); int g(int, double, long double, struct { char c; }) { return 1; } int main(void) { return 0; }",
	"int main(int argc) { return argc; }",
	"int main(int argc, ...) { return argc; }",
	"struct S { int a; }; int f(struct S, int, int[3], int (*)(int), void (*)(), double) { return 0; } int main(void) { return 0; }",
	"static int f(unsigned char, __int128, long double _Complex) { return 1; } int main(void) { return f(0, 0, 0); }",
}

func init() {
	compileSeeds = append(compileSeeds, callsPrograms...)
}

// TestCallsRefusals: the calls of callsRefusals are refused with their
// reason, never compiled to an access outside the callee's frame.
func TestCallsRefusals(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range callsRefusals {
		_, err := compile(t, f, tc.src)
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || u.What != tc.what {
			t.Errorf("%q: %v, want unsupported %q", tc.src, err, tc.what)
		}
	}
}

// TestMainSignatures: a main that clang rejects at compile time is refused
// with clang's diagnostic, and clang rejects it too (the oracle); a K&R main
// with the right types still compiles and exits as clang's.
func TestMainSignatures(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ src, what string }{
		{"int main(int argc, int argv){ return argc + 40; }", "second parameter of 'main' (argument vector) must be of type 'char **'"},
		{"int main(char **argv, int argc){ return 40; }", "first parameter of 'main' (argument count) must be of type 'int'"},
		{"int main(unsigned argc, char **argv){ return argc + 40; }", "first parameter of 'main' (argument count) must be of type 'int'"},
		{"int main(int argc, char **argv, int envp){ return 40; }", "third parameter of 'main' (environment) must be of type 'char **'"},
		{"int main(int argc, char **argv, char **envp, char **more){ return 40; }", "too many parameters to 'main': must be 0 or 3 or fewer"},
	} {
		_, err := compile(t, h.front, tc.src)
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || u.What != tc.what {
			t.Errorf("%q: %v, want unsupported %q", tc.src, err, tc.what)
		}
		if _, err := h.theirs(tc.src); err == nil {
			t.Errorf("%q: clang accepts it", tc.src)
		}
	}
	for _, src := range []string{
		"int main(argc, argv) int argc; char **argv; { return argc + 40; }",
		"int main(argc, argv) int argc; char *argv[]; { return argc + 40; }",
		"int main(argc, argv, envp) int argc; char **argv, **envp; { return argc + 40; }",
	} {
		h.check(src)
	}
}

// TestLibClash: a unit that declares or defines a compiler-rt routine the
// generated code calls (__addtf3 for long double +, __multi3 for __int128 *)
// with another type is refused, in either order of the user's call and the
// generated one, never compiled to a call that does not validate.
func TestLibClash(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	const ld = "long double h(long double a){ return a + a; }"
	const i128 = "__int128 h(__int128 a){ return a * a; }"
	for _, src := range []string{
		"int __addtf3(); int g(void){ return __addtf3(1); } " + ld,
		ld + " int __addtf3(); int g(void){ return __addtf3(1); }",
		"int __addtf3(int); int g(void){ return __addtf3(1); } " + ld,
		"int __addtf3(int a){ return a; } " + ld,
		ld + " int __addtf3(int a){ return a; }",
		"int __multi3(); int g(void){ return __multi3(1); } " + i128,
		i128 + " int __multi3(); int g(void){ return __multi3(1); }",
		"int __multi3(int a){ return a; } " + i128,
	} {
		_, err := compile(t, f, src)
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) {
			t.Errorf("%q: %v, want unsupported", src, err)
		}
	}
}

// TestCallsManyArguments: a call with a thousand arguments, to a function
// that has none or one, is compiled to a module that validates (the extra
// arguments are evaluated and dropped) or refused, never a panic.
func TestCallsManyArguments(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.TrimSuffix(strings.Repeat("1, ", 1000), ", ")
	for _, def := range []string{"int f() { return 1; }", "int f(a) int a; { return a; }", "int f(a, b) int a, b; { return a + b; }"} {
		src := def + "\nint main() { return f(" + args + "); }"
		if _, err := compile(t, f, src); err != nil {
			var u *wasmgen.Unsupported
			if !errors.As(err, &u) {
				t.Errorf("%s: %v", def, err)
			}
		}
	}
}
