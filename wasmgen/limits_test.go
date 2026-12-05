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
