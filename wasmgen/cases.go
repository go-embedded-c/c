package wasmgen

import (
	"fmt"
	"slices"

	"github.com/go-embedded-c/c/internal/cc"
)

// Invalid is a program the C language, or the GNU extension it uses, does not
// allow: the front end does not catch it, the generator refuses it. It is not
// a construct that is not supported yet, which is *Unsupported.
type Invalid struct {
	Pos  string // file:line:col
	What string
}

func (e *Invalid) Error() string { return fmt.Sprintf("%s: %s", e.Pos, e.What) }

// caseSpan is the values a case label matches, converted to the promoted type
// of the controlling expression, lo <= hi in that type's order.
type caseSpan struct {
	lo, hi int64
	label  *cc.LabeledStatement
}

// above reports lo > hi in the order of s: the values of an unsigned type are
// kept zero-extended, but those of a 64-bit one need the unsigned compare.
func above(lo, hi int64, s scalar) bool {
	if s.signed {
		return lo > hi
	}
	return uint64(lo) > uint64(hi)
}

// overlapping refuses two case labels, or ranges, that share a value (C11
// 6.8.4.2p3 "no two of the case constant expressions shall have the same
// value"; GCC and clang: duplicate case value). The spans are sorted once, so
// the check is O(n log n) in the number of labels.
func overlapping(spans []caseSpan, s scalar) error {
	sorted := slices.Clone(spans)
	slices.SortStableFunc(sorted, func(a, b caseSpan) int {
		switch {
		case above(a.lo, b.lo, s):
			return 1
		case above(b.lo, a.lo, s):
			return -1
		}
		return 0
	})
	for i := 1; i < len(sorted); i++ {
		// Spans before i do not overlap one another, so the greatest hi is
		// the previous span's.
		if !above(sorted[i].lo, sorted[i-1].hi, s) {
			return &Invalid{Pos: sorted[i].label.Position().String(), What: "duplicate case value"}
		}
	}
	return nil
}
