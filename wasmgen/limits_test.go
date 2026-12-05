package wasmgen_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/wasmgen"
)

// TestModuleLimit: MaxModuleBytes bounds the function bodies and the data
// segments of the whole object, padding included, and each refusal comes
// from the site that would have built the bytes: the line in want, or the
// file alone for the padding, which is known once the segment is placed.
func TestModuleLimit(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	const mib = 1 << 20
	for _, tc := range []struct {
		src   string
		limit int
		want  string // "" accepted, else the start of the refusal's position
	}{
		// Two file-scope objects: exactly at the limit, and one byte past.
		{"char a[1048576];\nchar b[1048576];", 2 * mib, ""},
		{"char a[1048576];\nchar b[1048576];", 2*mib - 1, "t.c:2:"},
		// A static local and a compound literal, refused where they are.
		{"char *f(void) {\nstatic char s[1048576]; return s; }", mib - 1, "t.c:2:"},
		{"char *f(void) {\nstatic char s[1048576]; return s; }", mib, "t.c:1:"},
		{"int x;\nchar *p = (char[1048576]){0};", mib, "t.c:2:"},
		// A function body: alone, and counted before a later object.
		{"int f(void) { return 0; }", 2, "t.c:1:"},
		{"int f(void) { return 0; }\nchar *g(void) { static char s[1048576]; return s; }", mib + 2, "t.c:2:"},
		// The padding that aligns x after y.
		{"char y;\n_Alignas(1048576) char x;", mib, "t.c"},
		{"char y;\n_Alignas(1048576) char x;", mib + 1, ""},
		// A relocation per element: 16 KiB of data and 16 bytes counted for
		// each of the 4096 relocations, 64 KiB, which 80 KiB refuses where
		// the initialiser is, the segment not placed yet.
		{"int x;\nint *p[4096] = {[0 ... 4095] = &x};", 96 << 10, ""},
		{"int x;\nint *p[4096] = {[0 ... 4095] = &x};", 80 << 10, "t.c:2:"},
		// Overridden ones are not counted twice.
		{"int x;\nint *p[4096] = {[0 ... 4095] = &x, [0 ... 4095] = &x};", 96 << 10, ""},
		// A compound literal is refused before its initialiser runs, which
		// would refuse it otherwise for g.
		{"int g;\nchar *p = (char[65536]){g};", 1024, "t.c:2:"},
		// A nested compound literal counts against its enclosing object.
		{"char *p[2] = {[0] = (char[65536]){0}};", 65536 + 8, "t.c:1:"},
		{"char *p[2] = {[0] = (char[65536]){0}};", 65536 + 8 + 16, ""},
		{"void f(void) {}\nvoid (*p[4096])(void) = {[0 ... 4095] = f};", 32 << 10, "t.c:2:"},
		// An alignment past 2^32 cannot wrap the offset back to 0.
		{"char y;\n_Alignas(8589934592) char x;", math.MaxInt, "t.c"},
	} {
		ast, err := f.Translate("t.c", []byte(tc.src))
		if err != nil {
			t.Fatalf("%q: %v", tc.src, err)
		}
		_, err = wasmgen.CompileLimits(ast, "t.c", wasmgen.Limits{MaxModuleBytes: tc.limit})
		var u *wasmgen.Unsupported
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q, limit %d: %v", tc.src, tc.limit, err)
		case tc.want == "":
		case !errors.As(err, &u) || u.What != "module larger than the limit":
			t.Errorf("%q, limit %d: %v, want the module limit", tc.src, tc.limit, err)
		case tc.want == "t.c" && u.Pos != "t.c", !strings.HasPrefix(u.Pos, tc.want):
			t.Errorf("%q, limit %d: refused at %s, want %s", tc.src, tc.limit, u.Pos, tc.want)
		}
	}
}
