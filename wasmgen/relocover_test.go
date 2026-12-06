package wasmgen_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// TestOverriddenRelocation: a later designator for the same element replaces
// the earlier one, a pointer by a number as well as by another pointer, and
// leaves no relocation of the earlier one behind (C11 6.7.9p19).
func TestOverriddenRelocation(t *testing.T) {
	h := newHarness(t)
	for _, src := range []string{
		"int x, y; int *p[2] = {[0] = &x, [0] = &y};\nint main(void) { return (p[0] == &y) + 2 * (p[1] == 0); }",
		"int x; int *p[2] = {[0] = &x, [0] = 0};\nint main(void) { return (p[0] == 0) + 2 * (p[1] == 0); }",
		"int x; int *p[4] = {[0 ... 3] = &x, [0 ... 3] = &x, [1] = 0};\nint main(void) { return (p[0] == &x) + 2 * (p[1] == 0) + 4 * (p[3] == &x); }",
		"void f(void) {} void g(void) {} void (*p[2])(void) = {[0] = f, [0] = g, [1] = f, [1] = 0};\nint main(void) { return (p[0] == g) + 2 * (p[1] == 0); }",
		"int x; struct s { int *a; long b; } v = {.a = &x, .a = (int *)0};\nint main(void) { return v.a == 0; }",
	} {
		h.check(src)
	}
}

// TestComplitAddressConstant: the address of a compound literal cast to an
// integer is an address, not the value of its first element, which cc/v4's
// constant value reports for it.
func TestComplitAddressConstant(t *testing.T) {
	h := newHarness(t)
	for _, src := range []string{
		"struct u { int a; int b; };\nlong o = (long)&((struct u *)(long)&(int){7})->b;\nint main(void) { return *(int *)(o - 4); }",
		"struct u { int a; int b; };\nlong o = (long)&((struct u *)(long)&((struct u *)0)->b)->b;\nint main(void) { return o; }",
		"struct u { int a; int arr[2]; } v = {1, {2, 3}};\nlong o = (long)((struct u *)&v)->arr;\nint main(void) { return *(int *)o; }",
		"long l = (long)(int[2]){5, 6};\nint main(void) { return *(int *)l; }",
		"long l = (long)\"AB\";\nint main(void) { return *(char *)l; }",
		"static const int k[1] = {5};\nlong l = (long)k;\nint main(void) { return *(int *)l; }",
		"int a[1] = {(int)&(int){0x5a5b5c5d}};\nint main(void) { return *(int *)a[0] == 0x5a5b5c5d; }",
		"int a[1] = {(int)(char[4]){7}};\nint main(void) { return *(char *)a[0] == 7; }",
		"long l = (long)(unsigned)&(int){3};\nint main(void) { return *(int *)l == 3; }",
		"int z = (int)(char *)0;\nint main(void) { return z == 0; }",
		"struct s { int a; int f; };\nstatic const unsigned long off[1] = {(unsigned long)&((struct s *)0)->f};\nint main(void) { return off[0]; }",
		"struct s { int a; int f; };\nint o = (int)&((struct s *)0)->f;\nint main(void) { return o; }",
		"struct t { char c; int a[4]; };\nint o = (int)&((struct t *)0)[2].a;\nint main(void) { return o; }",
		"struct t { char c; int a[4]; };\nint o = (int)&(*(struct t *)0).c;\nint main(void) { return o + 1; }",
		"struct s { int a; int f; } v;\nlong o = (long)&((struct s *)&v)->f;\nint main(void) { return (struct s *)(o - 4) == &v; }",
		"int main(void) { long o = (long)&((char *)0)[(long)&(int){7}]; return o != 7; }",
		"struct u { int a; int b; int arr[2]; };\nint main(void) { long o = (long)&((struct u *)0)[(long)&(int){1}].b; return o != 20; }",
		"struct u { int a; int b; int arr[2]; };\nint main(void) { long o = (long)&((struct u *)0)[1].b; return o; }",
	} {
		h.check(src)
	}
}

// TestCastChainIsLinear: a chain of integer and pointer casts is walked once;
// a walk that recursed per pointer link took 1.5 s at 24 links and did not
// return at 40, where 2000 links take milliseconds.
func TestCastChainIsLinear(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	// the second nests offsetof in the integer of a null-based address,
	// where nullBased hands the integer back to intValue
	for _, src := range []string{
		"int a = " + strings.Repeat("(int)(char *)", 2000) + "0;",
		"struct w { int a; };\nlong a = (long)" + strings.Repeat("&((struct w *)(long)", 2000) + "0" + strings.Repeat(")->a", 2000) + ";",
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
			t.Fatal("2000 casts took more than 30 s: the walk is not linear")
		}
	}
}

// TestRelocationWalkIsLinear: replacing a leaf walks the shorter of its
// bytes and the relocations, so 65536 pointers cost 65536 short walks; the
// map alone would be 2^32 steps, minutes rather than the few hundred
// milliseconds this takes, which leaves the bound room for a loaded host.
func TestRelocationWalkIsLinear(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	ast, err := f.Translate("t.c", []byte("int x;\nint *p[65536] = {[0 ... 65535] = &x};"))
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
		t.Fatal("65536 relocations took more than 30 s: the walk is quadratic")
	}
}

// TestComplitInitializerRefused: the refusal of a compound literal's
// initialiser reaches the caller, rather than an object holding zeros, and
// so does an address in a vector leaf, which clang refuses as not a
// compile-time constant and which was written as 0.
func TestComplitInitializerRefused(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		"int g;\nint *p = (int[1]){g};",
		"typedef int v4 __attribute__((vector_size(16))); int x;\nv4 a[1] = {(v4){(int)&x, 1}};",
		"typedef long v2 __attribute__((vector_size(2 * sizeof(long)))); int x;\nstruct { v2 v; } s = {(v2){1, (long)&x}};",
	} {
		ast, err := f.Translate("t.c", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		_, err = wasmgen.Compile(ast, "t.c")
		var u *wasmgen.Unsupported
		if !errors.As(err, &u) || u.What != "non-constant initializer" || !strings.HasPrefix(u.Pos, "t.c:2:") {
			t.Errorf("%q: got %v, want the non-constant initializer refused at t.c:2", src, err)
		}
	}
}
