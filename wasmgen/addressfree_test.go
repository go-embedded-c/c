package wasmgen_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// TestAddressUnderOperator: cc/v4 folds an operator over an address cast to
// an integer from the value of the object the address designates, so
// (long)&(int){7} + 0 was 7. The integer is taken from cc/v4 only when no
// address is under the operator; the null-based offsetof idiom still folds.
func TestAddressUnderOperator(t *testing.T) {
	h := newHarness(t)
	for _, src := range []string{
		"int main(void) { long o = (long)&(int){7} + 0; return o == 7; }",
		"int main(void) { return (long)&(int){7} != 0; }",
		"int main(void) { return !(long)&(int){7}; }",
		"int main(void) { long o = -(long)&(int){7}; return o == -7; }",
		"int main(void) { long o = ~(long)&(int){7}; return o == ~7L; }",
		"int main(void) { long o = 1 ? (long)&(int){7} : 0; return o == 7; }",
		"int main(void) { long o = (0, (long)&(int){7}); return o == 7; }",
		"int main(void) { long o = (long)(int[1]){7} * 1; return o == 7; }",
		"int main(void) { long o = (long)&((char *)0)[(long)&(int){7} + 0]; return o == 7; }",
		"int main(void) { long o = (long)&((char *)0)[1 ? (long)&(int){7} : 0]; return o == 7; }",
		"int main(void) { long o = (long)&((char *)0)[0, (long)&(int){7}]; return o == 7; }",
		"int main(void) { long o = (long)&((char *)((long)&(int){7} + 0))[0]; return o == 7; }",
		// under an index, a _Generic or a call: nodes the walk refuses unless it
		// knows them
		`int main(void) { return "AB"[(long)&(int){1} == 1]; }`,
		"int main(void) { return _Generic(0, int: (long)&(int){7} + 0) == 7; }",
		"int main(void) { return __builtin_expect((long)&(int){7} + 0, 7) == 7; }",
		"int main(void) { return __builtin_choose_expr(1, (long)&(int){7} + 0, 5) == 7; }",
		// an arm that is never evaluated does not matter
		"long o = 1 ? 5 : (long)&(int){7};\nint main(void) { return o; }",
		"long o = 0 ? (long)&(int){7} : 5;\nint main(void) { return o; }",
		"long o = 0 && (long)&(int){7};\nint main(void) { return o; }",
		"long o = 1 || (long)&(int){7};\nint main(void) { return o; }",
		"long g = _Generic(0, int: 5, long: (long)&(int){7});\nint main(void) { return g; }",
		// controls: offsetof under an operator and sizeof of an address fold
		"struct s { int a; int f; };\nlong o = (long)&((struct s *)0)->f + 1;\nint main(void) { return o; }",
		"struct s { int a; int f; };\nlong d = (long)&((struct s *)0)->f - (long)&((struct s *)0)->a;\nint main(void) { return d; }",
		"struct s { int a; int f; };\nlong o = 1 ? (long)&((struct s *)0)->f : 9;\nint main(void) { return o; }",
		"int x;\nlong n = sizeof((long)&x + 1);\nint main(void) { return n; }",
		// an element of a string literal and a scalar compound literal are values
		"int main(void) { return L\"a\" \"b\"[1] == L'b'; }",
		"long c = \"AB\"[1] + 1;\nint main(void) { return c; }",
		"int main(void) { return (int){3} + ((struct { int a, b; }){1, 8}).b; }",
		"struct s { int a; int f; };\nchar b[(long)&((struct s *)0)->f * 2];\nint main(void) { return sizeof b; }",
	} {
		h.check(src)
	}
}

// TestAddressUnderOperatorRefused: a static initialiser that is an operator
// over an address is refused loudly rather than written as the value of the
// object it designates.
func TestAddressUnderOperatorRefused(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		"int pad;\nlong l = (long)&(int){7} + 0;",
		"int pad;\nlong l = 1 ? (long)&(int){7} : 0;",
		"int pad;\nlong l = (long)&((char *)0)[(long)&(int){7} + 0];",
		"int pad;\nlong l = _Generic(0, int: (long)&(int){7} + 0);",
		// a refusal inside the chosen association is the selection's own
		"int pad;\nint f(void) { return _Generic(0, int: __builtin_clrsb(1.5)); }",
		"int pad;\nlong l = 0 ? 5 : (long)&(int){7};",
		"int pad;\nlong l = 1 && (long)&(int){7};",
		// cc/v4 folds __builtin_choose_expr from its arguments
		"int pad;\nlong l = __builtin_choose_expr(1, (long)&(int){7} + 0, 5);",
		// the high bound of a case range
		"int pad;\nint f(int x) { switch (x) { case 0 ... (long)&(int){7} + 0: return 1; } return 0; }",
		// an address nested in a compound literal under an operator
		"int pad;\nlong l = (long)(int){(long)&(int){7}} + 0;",
		"int pad;\nlong l = (long)&((char *)(long)(int){(long)&(int){7}})[0];",
		// an array whose bound is an address is variable length: its size is
		// that address, never the value it designates
		"int pad;\nlong l = sizeof(char[(long)&(int){7} + 0]);",
		"int pad;\nlong l = sizeof(char[(long)&(int){7}]) + 0;",
		"int pad;\nlong l = sizeof(*(char (*)[(long)&(int){7} + 0])0);",
		"int pad;\nlong l = (long)&((char *)0)[sizeof(char[(long)&(int){7} + 0])];",
		"int pad;\nint f(int x) { switch (x) { case sizeof(char[(long)&(int){7}]): return 1; } return 0; }",
		"int pad;\nint f(void) { return sizeof(char[(long)&(int){7} + 0]); }",
		"int pad;\nint f(void) { char b[(long)&(int){7}]; return sizeof b; }",
		// a bound that takes sizeof of its own structure, which clang refuses
		// as incomplete: judging the type meets the type again
		"struct S { char a[1 + 0*sizeof(struct S)]; };\nint f(struct S *p) { return sizeof(*p); }",
		"union U { char a[1 + 0*sizeof(union U)]; int i; };\nint f(union U *p) { return sizeof(*p); }",
	} {
		ast, err := f.Translate("t.c", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		_, err = wasmgen.Compile(ast, "t.c")
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || !strings.HasPrefix(u.Pos, "t.c:2:") {
			t.Errorf("%q: got %v, want a refusal at line 2", src, err)
		}
	}
}

// TestAddressFreeIsLinear: a chain of 2000 operators over an offsetof is
// walked once per fold, without a stack frame per operator.
func TestAddressFreeIsLinear(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		"struct w { int a; int b; };\nlong a = (long)&((struct w *)0)->b" + strings.Repeat(" + 1", 2000) + ";",
		"int main(void) { long a = (0" + strings.Repeat(", 1", 2000) + "); return a; }",
		"long a = " + strings.Repeat("1 ? 1 : ", 2000) + "0;",
		"long a = " + strings.Repeat("0 ? 0 : ", 2000) + "1;",
		"long a = 1" + strings.Repeat(" && 1", 2000) + ";",
	} {
		ast, err := f.Translate("t.c", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := wasmgen.Compile(ast, "t.c")
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("2000 operators took more than 30 s: the walk is not linear")
		}
	}
}

// TestHasVLAIsLinear: each type in a chain of 60 is judged once. An array
// bound holding sizeof of the previous typedef twice, or a union holding two
// members of the previous union, doubles an unmemoised walk at each step:
// 2^60 visits never finish.
func TestHasVLAIsLinear(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	const depth = 60
	var typedefs, unions strings.Builder
	typedefs.WriteString("typedef char T0[1];\n")
	unions.WriteString("union U0 { char c; };\n")
	for k := 1; k <= depth; k++ {
		fmt.Fprintf(&typedefs, "typedef char T%d[1 + 0*sizeof(T%d) + 0*sizeof(T%d)];\n", k, k-1, k-1)
		fmt.Fprintf(&unions, "union U%d { union U%d m0, m1; };\n", k, k-1)
	}
	fmt.Fprintf(&typedefs, "long l = sizeof(T%d);\n", depth)
	fmt.Fprintf(&unions, "long l = sizeof(union U%d);\n", depth)
	for _, src := range []string{typedefs.String(), unions.String()} {
		ast, err := f.Translate("t.c", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := wasmgen.Compile(ast, "t.c")
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("a chain of %d types took more than 30 s: hasVLA is not memoised", depth)
		}
	}
}
