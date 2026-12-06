package wasmgen_test

import (
	"errors"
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
		// controls: offsetof under an operator and sizeof of an address fold
		"struct s { int a; int f; };\nlong o = (long)&((struct s *)0)->f + 1;\nint main(void) { return o; }",
		"struct s { int a; int f; };\nlong d = (long)&((struct s *)0)->f - (long)&((struct s *)0)->a;\nint main(void) { return d; }",
		"struct s { int a; int f; };\nlong o = 1 ? (long)&((struct s *)0)->f : 9;\nint main(void) { return o; }",
		"int x;\nlong n = sizeof((long)&x + 1);\nint main(void) { return n; }",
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
