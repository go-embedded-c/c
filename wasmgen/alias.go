package wasmgen

import (
	"maps"
	"slices"

	"github.com/go-embedded-c/c/internal/cc"
)

// The alias attribute (GCC manual, Common Variable Attributes and Common
// Function Attributes, "alias"):
//
//	extern int b __attribute__((alias("a")));
//
// declares b as another name for the symbol a, "defined in the same
// translation unit"; b and a are the same storage. The target is untrusted
// text, so every misuse is an error: a target that is not defined here, an
// alias of itself or of another alias (a chain, hence a cycle), a function
// aliased to a variable or the reverse, a different type, and an alias that
// is itself defined.
//
// The generator has no symbol that names another: a use of b is compiled as
// a use of a. b is therefore not a symbol of the object, which a use from
// another unit would need (a follow-up).

// aliasDecl is one alias declaration: the name it declares and the target
// the attribute names.
type aliasDecl struct {
	d      *cc.Declarator
	target string
}

// aliasName returns the target named by the alias attribute of d, or "".
// The attribute sits on the type: on the array type, or on its element.
func aliasName(d *cc.Declarator) string {
	t := d.Type()
	for range 64 {
		if a := t.Attributes(); a != nil && a.Alias() != "" {
			return a.Alias()
		}
		at, ok := t.(*cc.ArrayType)
		if !ok {
			return ""
		}
		t = at.Elem()
	}
	return ""
}

// noteAlias records the alias declaration d, if it is one.
func (m *module) noteAlias(d *cc.Declarator) {
	if d.IsTypename() {
		return
	}
	if t := aliasName(d); t != "" {
		if m.aliases == nil {
			m.aliases = map[string]aliasDecl{}
		}
		if _, ok := m.aliases[d.Name()]; !ok {
			m.aliases[d.Name()] = aliasDecl{d, t}
		}
	}
}

// noteDefinition records d as the definition of its name, an object or a
// function.
func (m *module) noteDefinition(d *cc.Declarator) {
	if m.defs == nil {
		m.defs = map[string]*cc.Declarator{}
	}
	m.defs[d.Name()] = d
}

// aliasTarget returns the declarator an alias of name stands for, nil when
// name is not an alias. It does not follow a chain: a chain is refused.
func (m *module) aliasTarget(name string) (*cc.Declarator, error) {
	a, ok := m.aliases[name]
	if !ok {
		return nil, nil
	}
	if a.target == name {
		return nil, unsupported(a.d, "alias "+name+" of itself")
	}
	if _, ok := m.aliases[a.target]; ok {
		return nil, unsupported(a.d, "alias "+name+" of the alias "+a.target)
	}
	if _, ok := m.defs[name]; ok {
		return nil, unsupported(a.d, "alias "+name+" is also defined")
	}
	t := m.defs[a.target]
	if t == nil {
		return nil, unsupported(a.d, "alias "+name+" of "+a.target+", which is not defined in this unit")
	}
	if (a.d.Type().Kind() == cc.Function) != (t.Type().Kind() == cc.Function) {
		return nil, unsupported(a.d, "alias "+name+" of "+a.target+" of another kind: a function and a variable")
	}
	if !a.d.Type().IsCompatible(t.Type()) {
		return nil, unsupported(a.d, "alias "+name+" of "+a.target+" of another type: "+typeName(a.d.Type())+" and "+typeName(t.Type()))
	}
	return t, nil
}

// checkAliases refuses a misused alias even when nothing uses it.
func (m *module) checkAliases() error {
	for _, name := range slices.Sorted(maps.Keys(m.aliases)) {
		if _, err := m.aliasTarget(name); err != nil {
			return err
		}
	}
	return nil
}
