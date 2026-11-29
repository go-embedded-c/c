package wasmgen_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// The static initialization of a flexible array member (GCC manual, Zero
// Length: "GCC allows static initialization of flexible array members"; gcc
// torture pr33382.c, 20010924-1.c). Clang wasm32 accepts it for the outermost
// structure of an object of static storage duration, and nothing else.

// famInitProgram: the storage holds the elements the initializer gave, sizeof
// stays the size without them, the elements sit at the member's offset (its
// alignment, the padding before it), the storage is rounded to the alignment
// of the structure, and the bytes of every object are the same as clang's.
const famInitProgram = `#include <stdio.h>
#include <stddef.h>
#include <string.h>
#define DUMP(o, n) do { const unsigned char *p_ = (const unsigned char *)&(o); int i_; printf(#o " %zu:", sizeof(o)); for (i_ = 0; i_ < (n); i_++) printf(" %02x", p_[i_]); printf("\n"); } while (0)
struct Foo { int i; int j[]; };
struct Foo x = { 1, { 2, 0, 2, 3 } };
struct C { char c; char p[]; };
struct C a3 = { 'o', "wx" };
struct C a4 = { '9', { 'e', 'b' } };
struct D { char c; double d[]; };
struct D dd = { 1, { 1.5, 2.5, 3.5 } };
struct E { int a; short s[]; };
struct E e0 = { 1, {} };
struct E e1 = { 2, { 3, 4, 5 } };
struct G { double d; char c; char p[]; };
struct G g = { 1.5, 'q', "abcdefghij" };
struct G g2 = { 2.5, 'r', { 's' } };
struct H { int a; char p[]; };
struct H h = { 7, "" };
struct Foo des = { .i = 1, .j = { [2] = 9 } };
struct Foo des2 = { .j = { 4, 5 }, .i = 3 };
struct Foo bare = { 1, 2 };
struct P { const char *s; int n[]; };
struct P p = { "str", { 1, 2 } };
struct Q { long long l; long long q[]; };
struct Q q0 = { 5, { -1, 0, 1 } };
int after = 77;
int main(void) {
	static struct Foo loc = { 5, { 6, 7 } };
	static struct C lc = { 'z', "yx" };
	DUMP(x, 20); DUMP(a3, 4); DUMP(a4, 3); DUMP(dd, 32); DUMP(e0, 4); DUMP(e1, 12);
	DUMP(g, 24); DUMP(g2, 16); DUMP(h, 5); DUMP(des, 16); DUMP(des2, 12); DUMP(bare, 8);
	DUMP(q0, 32); DUMP(loc, 12); DUMP(lc, 4);
	printf("%d %s %d %d\n", p.n[1], p.s, p.n[0], (int)sizeof p);
	printf("%zu %zu %zu %zu %zu\n", sizeof(struct Foo), sizeof(struct C), sizeof(struct D), sizeof(struct G), sizeof(struct Q));
	printf("%zu %zu %zu %zu\n", offsetof(struct Foo, j), offsetof(struct D, d), offsetof(struct G, p), offsetof(struct E, s));
	printf("%d %d %d %d\n", x.j[3], a3.p[1], (int)dd.d[2], e1.s[2]);
	printf("%d %d %d\n", (int)((char *)x.j - (char *)&x), (int)((char *)dd.d - (char *)&dd), (int)((char *)g.p - (char *)&g));
	printf("%d %d\n", (int)strlen(a3.p), after);
	return 0;
}
`

// famRefusals: what clang refuses ("initialization of flexible array member is
// not allowed") and the bounds of the storage computed for the tail. Each is
// refused by name, never compiled and never a panic.
var famRefusals = []struct{ src, what string }{
	{"struct Foo { int i; int j[]; }; struct O { struct Foo f; int k; }; struct O o = { { 1, { 2 } }, 3 }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; struct N { int k; struct Foo f; }; struct N n = { 1, { 2, { 3, 4 } } }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; struct N { int k; struct Foo f; }; struct N n = { 1, 2, 3 }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; struct Foo ar[2] = { { 1, { 2 } }, { 3 } }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; struct Foo ar[] = { { 1, { 2 } } }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; union U { int a; struct Foo f; } u = { .f = { 1, { 2 } } }; int main(void) { return 0; }", famNested},
	{"struct Foo { int i; int j[]; }; int main(void) { struct Foo a = { 1, { 2 } }; return a.i; }", famAuto},
	{"struct Foo { int i; int j[]; }; int main(void) { struct Foo a = { 1, 2 }; return a.i; }", famAuto},
	{"struct Foo { int i; int j[]; }; int main(void) { struct Foo a = { .j = { 2 } }; return a.i; }", famAuto},
	{"struct C { char c; char p[]; }; int main(void) { struct C a = { 1, \"ab\" }; return a.c; }", famAuto},
	{"struct Foo { int i; int j[]; }; int f(void) { struct Foo a = { 1, { 2 } }; return a.i; } int main(void) { return f(); }", famAuto},
	{"struct Foo { int i; int j[]; }; int main(void) { struct Foo *p = &(struct Foo){ 1, { 2 } }; return p->i; }", "initialization of a flexible array member in a compound literal"},
	{"struct Foo { int i; int j[]; }; struct Foo *p = &(struct Foo){ 1, { 2 } }; int main(void) { return 0; }", "initialization of a flexible array member in a compound literal"},
	// The storage is bounded: an element far out is refused before anything
	// is allocated, and an index whose byte offset wraps is no way round it.
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [100000000] = 1 } }; int main(void) { return 0; }", famLarge},
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [4194303] = 1 } }; int main(void) { return 0; }", famLarge},
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [0x7fffffff] = 1 } }; int main(void) { return 0; }", famLarge},
	{"struct B { char c; char p[]; }; struct B x = { 1, { [0x7fffffff] = 1 } }; int main(void) { return 0; }", famLarge},
	{"struct B { char c; char p[]; }; struct B x = { 1, { [16777215] = 1 } }; int main(void) { return 0; }", famLarge},
	{"struct Foo { int i; int j[]; }; struct Foo x; struct Foo x = { 1, { 2 } }; int main(void) { return x.j[0]; }", "definition larger than its tentative one"},
	// Past 2^31-1 the front end refuses the index itself.
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [0x7fffffffffffffff] = 1 } }; int main(void) { return 0; }", "invalid array index"},
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [0x1fffffffffffffff] = 1 } }; int main(void) { return 0; }", "invalid array index"},
	{"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [0x4000000000000000] = 1 } }; int main(void) { return 0; }", "invalid array index"},
	{"struct B { char c; char p[]; }; struct B x = { 1, { [0x80000000] = 1 } }; int main(void) { return 0; }", "invalid array index"},
}

const (
	famNested = "initializer of a flexible array member that is not the outermost structure of the object"
	famAuto   = "initializer of a flexible array member in an automatic object"
	famLarge  = "flexible array member initializer larger than the limit"
)

func init() {
	// Accepted seeds, including the empty tail.
	compileSeeds = append(compileSeeds,
		"struct Foo { int i; int j[]; }; struct Foo x = { 1, { 2, 0, 2, 3 } }; int main(void) { return x.j[3]; }",
		"struct Foo { int i; int j[]; }; struct Foo x = { 1, {} }; int main(void) { return x.i; }",
		"struct Foo { int i; int j[]; }; struct Foo x = { 1 }; int main(void) { return x.i; }",
		"struct Foo { int i; int j[]; }; struct Foo x = { .j = {} }; int main(void) { return x.i; }",
		"struct Foo { int i; int j[]; }; struct Foo x = { .j = { [3] = 5 } }; int main(void) { return x.j[3]; }",
		"struct C { char c; char p[]; }; struct C x = { 1, \"\" }; int main(void) { return x.c; }",
		"struct C { char c; char p[]; }; struct C x = { 1, \"wx\" }; int main(void) { static struct C y = { 2, { 'a' } }; return x.p[1] + y.p[0]; }",
		"struct Foo { int i; int j[]; }; struct Foo x; struct Foo x = { 1 }; int main(void) { return x.i; }",
		"struct G { double d; char c; char p[]; }; struct G g = { 1.5, 'q', \"abcdefghij\" }; int main(void) { return g.p[9]; }",
	)
}

// TestFlexibleInitLimit: the storage of exactly the limit (16 MiB) is accepted,
// one byte more is refused.
func TestFlexibleInitLimit(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		idx  string
		want bool
	}{{"16777214", true}, {"16777215", false}} {
		src := "struct B { char c; char p[]; }; struct B x = { 1, { [" + tc.idx + "] = 1 } }; int main(void) { return 0; }"
		ast, err := front.Translate("t.c", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		_, err = wasmgen.Compile(ast, "t.c")
		if (err == nil) != tc.want {
			t.Errorf("index %s: %v, accepted want %v", tc.idx, err, tc.want)
		}
	}
}

// TestFlexibleInitRefusals: each refusal is an Unsupported with the expected
// name, and the program that the fuzz target also sees.
func TestFlexibleInitRefusals(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range famRefusals {
		ast, terr := front.Translate("t.c", []byte(tc.src))
		if terr != nil {
			// The front end's own refusal: the compound literal.
			if !strings.Contains(terr.Error(), tc.what) {
				t.Errorf("%q: front end: %v", tc.src, terr)
			}
			continue
		}
		_, err := wasmgen.Compile(ast, "t.c")
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || u.What != tc.what {
			t.Errorf("%q: %v, want unsupported %q", tc.src, err, tc.what)
		}
	}
}
