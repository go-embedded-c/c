package wasmgen

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/cc"
	"github.com/go-embedded-c/c/internal/cparse"
)

// noPanic runs f and turns a panic into an error, so that a guard whose
// removal would crash is held by an assertion rather than by the crash.
func noPanic(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	f()
	return nil
}

// TestAddressFreeGenericWithoutAssociation: the front end refuses a _Generic
// whose type matches no association, so a source cannot reach the walk with
// one; a node built without its association is refused, not dereferenced.
func TestAddressFreeGenericWithoutAssociation(t *testing.T) {
	n := &cc.PrimaryExpression{Case: cc.PrimaryExpressionGeneric, GenericSelection: &cc.GenericSelection{}}
	free := true
	if err := noPanic(func() { free = addressFree(n) }); err != nil {
		t.Fatal(err)
	}
	if free {
		t.Fatal("a _Generic with no selected association is address free")
	}
}

// TestRvalueGenericWithoutAssociation: the same node, typed by the front end
// and then stripped of its association, is refused by rvalue with its reason.
func TestRvalueGenericWithoutAssociation(t *testing.T) {
	f, err := cparse.New("", "")
	if err != nil {
		t.Fatal(err)
	}
	ast, err := f.Translate("t.c", []byte("int f(void) { return _Generic(0, int: 5); }"))
	if err != nil {
		t.Fatal(err)
	}
	var fn *cc.FunctionDefinition
	for u := ast.TranslationUnit; u != nil; u = u.TranslationUnit {
		if d := u.ExternalDeclaration; d.FunctionDefinition != nil {
			fn = d.FunctionDefinition
		}
	}
	if fn == nil {
		t.Fatal("no function definition")
	}
	var e cc.ExpressionNode
	for l := fn.CompoundStatement.BlockItemList; l != nil; l = l.BlockItemList {
		if s := l.BlockItem.Statement; s != nil && s.JumpStatement != nil {
			e = s.JumpStatement.ExpressionList
		}
	}
	if l, ok := e.(*cc.ExpressionList); ok {
		e = l.AssignmentExpression
	}
	p, ok := e.(*cc.PrimaryExpression)
	if !ok || p.Case != cc.PrimaryExpressionGeneric {
		t.Fatalf("the return operand is %T, want a _Generic", e)
	}
	// every exported field kept, the tokens give the refusal its position;
	// only the association the front end chose is dropped
	s := p.GenericSelection
	p.GenericSelection = &cc.GenericSelection{
		AssignmentExpression:   s.AssignmentExpression,
		GenericAssociationList: s.GenericAssociationList,
		Token:                  s.Token, Token2: s.Token2, Token3: s.Token3, Token4: s.Token4,
	}
	if err := noPanic(func() { _, err = Compile(ast, "t.c") }); err != nil {
		t.Fatal(err)
	}
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "generic selection with no association") {
		t.Fatalf("got %v, want the generic selection refused", err)
	}
}
