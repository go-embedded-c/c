package wasmgen_test

import "testing"

// TestTypesCompatibleClauses: each clause of gcc.c-torture's
// builtin-types-compatible-p.c alone, so a failure names it. Two anonymous
// enums are two types.
func TestTypesCompatibleClauses(t *testing.T) {
	h := newHarness(t)
	for _, c := range []string{
		"__builtin_types_compatible_p (int, const int)",
		"__builtin_types_compatible_p (typeof (hot), int)",
		"__builtin_types_compatible_p (typeof (hot), typeof (laura))",
		"__builtin_types_compatible_p (int[5], int[])",
		"__builtin_types_compatible_p (same1, same2)",
		"!__builtin_types_compatible_p (char *, int)",
		"!__builtin_types_compatible_p (char *, const char *)",
		"!__builtin_types_compatible_p (long double, double)",
		"!__builtin_types_compatible_p (typeof (i), typeof (d))",
		"!__builtin_types_compatible_p (typeof (dingos), typeof (cranberry))",
		"!__builtin_types_compatible_p (char, int)",
		"!__builtin_types_compatible_p (char *, char **)",
	} {
		src := "int i; double d; typedef enum { hot, dog, poo, bear } dingos; typedef enum { janette, laura, amanda } cranberry; typedef float same1; typedef float same2;\nint main(void){ return (" + c + ") ? 0 : 1; }"
		a, err := h.ours(src)
		b, err2 := h.theirs(src)
		if err != nil || err2 != nil || !same(a, b) {
			t.Errorf("%s: ours %+v %v clang %+v %v", c, a, err, b, err2)
		}
	}
}
