package wasmgen

import (
	"testing"

	"github.com/go-embedded-c/c/internal/cc"
)

// TestAddressFreeGenericWithoutAssociation: the front end refuses a _Generic
// whose type matches no association, so a source cannot reach the walk with
// one; a node built without its association is refused, not dereferenced.
func TestAddressFreeGenericWithoutAssociation(t *testing.T) {
	n := &cc.PrimaryExpression{Case: cc.PrimaryExpressionGeneric, GenericSelection: &cc.GenericSelection{}}
	if addressFree(n) {
		t.Fatal("a _Generic with no selected association is address free")
	}
}
