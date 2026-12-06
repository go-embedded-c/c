package wasmgen

import (
	"testing"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/cparse"
)

// TestNullBased: nullBased trusts cc/v4's folded value only for an address
// computed from a constant integer cast to a pointer. Most addresses it must
// refuse are ones cc/v4 does not fold either, so a program cannot tell the
// two apart; this asks nullBased itself.
func TestNullBased(t *testing.T) {
	front, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	const decl = "struct w { int a; int *p; int arr[2]; } g;\n"
	for _, tc := range []struct {
		expr string
		want bool
	}{
		{"&((struct w *)0)->a", true},
		{"&(*(struct w *)0).a", true},
		{"&((struct w *)0)[1].a", true},
		{"&((struct w *)(long)(char *)0)->a", true},
		{"(int *)0", true},
		{"&((struct w *)&g)->a", false},
		{"((struct w *)0)->p", false},                // a load from the null-based object
		{"(*(struct w *)0).p", false},                // the same through . on *
		{"&g.a", false},                              // a named object
		{"&((struct w *)(long)&g)->a", false},        // an integer that is an address
		{"&((struct w *)(long)&(int){7})->a", false}, // cc/v4 values it 7
		{"&((struct w *)0)->p[1]", false},            // indexes a loaded pointer
		{"&((struct w *)0)->arr[1]", false},          // an array base, which cc/v4 does not fold
		{"&((char *)0)[2]", true},
		{"&((char *)0)[(long)&(int){7}]", false},   // an index cc/v4 values 7
		{"&((char *)0)[(long)(int[1]){7}]", false}, // the same through an array
		{"&((struct w *)0)[(long)&g].a", false},    // an index that is an address
		{"g.p", false},
		{"&(struct w *)0", false}, // the address of a cast, not an object
	} {
		ast, err := front.Translate("t.c", []byte(decl+"void *q = "+tc.expr+";"))
		if err != nil {
			t.Fatalf("%s: %v", tc.expr, err)
		}
		var id *cc.InitDeclarator
		for l := ast.TranslationUnit; l != nil; l = l.TranslationUnit {
			if d := l.ExternalDeclaration.Declaration; d != nil && d.InitDeclaratorList != nil {
				id = d.InitDeclaratorList.InitDeclarator
			}
		}
		if id == nil || id.Initializer == nil {
			t.Fatalf("%s: no initialiser", tc.expr)
		}
		if got := nullBased(id.Initializer.AssignmentExpression); got != tc.want {
			t.Errorf("nullBased(%s) = %v, want %v", tc.expr, got, tc.want)
		}
	}
}
