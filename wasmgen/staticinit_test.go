package wasmgen

import (
	"errors"
	"testing"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/cparse"
	"github.com/go-embedded-c/c/internal/wasm"
)

// TestStaticInitBounds: a leaf that does not fit the storage handed to
// staticInit is refused, never written, for a plain leaf and a bit-field leaf,
// at the last byte and one past it. The front end gives every leaf an offset
// inside its object, so only a segment smaller than the object reaches it.
func TestStaticInitBounds(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		src  string
		size int // bytes of the segment
		ok   bool
	}{
		{"int a[2] = { 1, 2 };", 8, true},
		{"int a[2] = { 1, 2 };", 7, false},
		{"int a[2] = { 1, 2 };", 4, false},
		{"struct S { int a : 3; } s = { 1 };", 4, true},
		{"struct S { int a : 3; } s = { 1 };", 3, false},
		{"struct S { int a : 3; } s = { 1 };", 0, false},
	} {
		ast, err := front.Translate("t.c", []byte(tc.src))
		if err != nil {
			t.Fatal(err)
		}
		var id *cc.InitDeclarator
		for l := ast.TranslationUnit; l != nil; l = l.TranslationUnit {
			if d := l.ExternalDeclaration.Declaration; d != nil && d.InitDeclaratorList != nil {
				id = d.InitDeclaratorList.InitDeclarator
			}
		}
		if id == nil {
			t.Fatalf("%q: no initialised declarator", tc.src)
		}
		m := &module{o: &wasm.Object{}, strings: map[string]uint32{}}
		seg := &wasm.Segment{Init: make([]byte, tc.size)}
		err = func() (err error) {
			// Without the guard the write itself would panic: that is a
			// failure of the assertion, not a crash of the suite.
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%q in %d bytes: wrote outside the storage: %v", tc.src, tc.size, r)
				}
			}()
			return m.staticInit(id.Initializer, seg)
		}()
		var u *Unsupported
		if tc.ok && err != nil {
			t.Errorf("%q in %d bytes: %v", tc.src, tc.size, err)
		}
		if !tc.ok && (!errors.As(err, &u) || u.What != "initializer outside its object") {
			t.Errorf("%q in %d bytes: %v, want the refusal", tc.src, tc.size, err)
		}
	}
}
