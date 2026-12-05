package wasmgen

import (
	"math"
	"testing"
)

// TestModuleLimitDefaults: zero is 256 MiB, and a larger limit stops at
// maxModuleBytes, below where a 32-bit offset of the object would wrap.
func TestModuleLimitDefaults(t *testing.T) {
	for _, tc := range []struct{ in, want int }{
		{0, 256 << 20},
		{1, 1},
		{maxModuleBytes, maxModuleBytes},
		{math.MaxInt, maxModuleBytes},
	} {
		if got := (Limits{MaxModuleBytes: tc.in}).withDefaults().MaxModuleBytes; got != tc.want {
			t.Errorf("MaxModuleBytes %d: %d, want %d", tc.in, got, tc.want)
		}
	}
}
