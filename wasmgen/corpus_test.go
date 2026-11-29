package wasmgen_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/go-embedded-c/c/internal/oracle/oracletest"
	"github.com/go-embedded-c/c/wasmgen"
)

// gccTortureFloor is how many gcc 15.2.0 gcc.c-torture/execute files we
// compile, link and run with clang's exit status and output. A change of
// the generator must not lower it.
const gccTortureFloor = 1697 // ?: without a middle operand and case ranges, measured 2026-11-29: 1697 same, 0 different (constant_p, choose_expr, bcopy, clrsb, creall, cimagl and types_compatible_p, measured 2026-11-29: 1695 same, 0 different (the alias attribute: 1688, 3 known;vector compound literals as initializer leaves: 1686, char and short integer complex: 1684, classify_type and fmax/fmin: 1681,__label__ local labels: 1676, wide string array initialisers: 1674, variadic structures of one char or short: 1672, variable-length array parameters: 1669, block-scope variable-length arrays: 1667, __int128: 1662, aggregate statement expressions and casts to a union: 1650, vector attribute among the specifiers: 1647, GNU vectors: 1639, long double _Complex: 1617, integer complex: 1611, float and double _Complex: 1605, __func__: 1599, irreducible loops: 1595, labels as values: 1591, statement expressions: 1582, bit-fields of long long as narrow as int: 1577, Itanium bit-field layout: 1567, mode and packed: 1555, asm barriers, mode refused: 1552, long double: 1502, static member addresses and floating builtins: 1477, floating and byte builtins: 1472, computing builtins: 1440, function pointers: 1404, W7: 1381, compound literals: 1350, libc: 1327, W6: 1250, W5: 1160, W4d: 1049, W4c: 1005, W4b: 952, W4a: 762, W3: 454, W2: 10)

// knownDifferent are files whose result differs from clang's for a reason
// that is not the generator's, each examined. A file listed here that
// starts to agree is an error, so that the list stays true.
var knownDifferent = map[string]string{
	// The oracle compiles with -std=gnu89 (internal/oracle), where the
	// decimal constant 2810079215, too large for a 32-bit long, is an
	// unsigned long, so -2810079215 in expected_b[28] is 1484888081; cc/v4
	// and the test follow C99, where it is a long long. clang reports the
	// b >> 28 mismatch and aborts; our program passes. go-embedded-c/c#20.
	"shiftdi-2.c": "C89 vs C99 type of a decimal constant",
	// The test prints four addresses of locals with %p. Our frame is laid
	// out differently from clang's, so the addresses differ (measured
	// 2026-11-08: four times 0xfff8f against four times 0xfffa5); both
	// programs exit 0, and the four values agree within each program.
	"return-addr.c": "prints the addresses of stack objects",
	// (int)2147483648.0f is out of range, undefined (C11 6.3.1.4p1). We
	// saturate to INT_MAX, as the trunc_sat clang emits at run time does
	// and as the test expects; clang folds the constant conversion to
	// another value and the test aborts.
	"20031003-1.c": "out-of-range float to int conversion, folded by clang",
}

// TestCorpusGCCTorture runs the generator over the gcc torture suite and
// counts each file's fate: the same as clang, refused (by cause), or
// different. A file clang itself refuses does not count.
func TestCorpusGCCTorture(t *testing.T) {
	dir := oracletest.Dir(t, "CORACLE_GCC_TORTURE")
	h := newHarness(t)
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".c") {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	pass, frontRefused, differ := 0, 0, []string{}
	causes := map[string]int{}
	examples := map[string][]string{} // the first files of each cause
	fate := map[string]string{}       // by path under dir: "same", or what happened
	for _, p := range files {
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		ast, err := h.front.Translate(p, src)
		if err != nil {
			fate[rel] = "refused by the front end"
			frontRefused++
			continue
		}
		obj, err := wasmgen.Compile(ast, p)
		var u *wasmgen.Unsupported
		if errors.As(err, &u) {
			fate[rel] = "refused: " + u.What
			causes[u.What]++
			if len(examples[u.What]) < 3 {
				examples[u.What] = append(examples[u.What], filepath.Base(p))
			}
			continue
		}
		if err != nil {
			fate[rel] = "error"
			t.Errorf("%s: %v", p, err)
			continue
		}
		mod, err := h.tc.Link(context.Background(), obj)
		if err != nil {
			fate[rel] = "link: " + firstLine(err.Error())
			causes["link: "+firstLine(err.Error())]++
			continue
		}
		a, err := h.r.Run(context.Background(), mod, nil, nil)
		if err != nil {
			fate[rel] = "error"
			t.Errorf("%s: %v", p, err)
			continue
		}
		b, err := h.theirs(string(src))
		if err != nil {
			// We compiled it and clang did not: name it, so the count can be
			// followed back to the files.
			fate[rel] = "refused by clang"
			t.Logf("refused by clang, compiled by us: %s: %s", filepath.Base(p), firstLine(err.Error()))
			frontRefused++
			continue
		}
		name := filepath.Base(p)
		_, known := knownDifferent[name]
		fate[rel] = "different"
		if known {
			// Examined, and not the generator's: the gap lists it apart.
			fate[rel] = "known difference"
		}
		switch {
		case same(a, b) && known:
			t.Errorf("%s agrees with clang now: drop it from knownDifferent", name)
		case same(a, b):
			fate[rel] = "same"
			pass++
		case known:
			t.Logf("known difference: %s: %s", name, knownDifferent[name])
		default:
			differ = append(differ, name)
			t.Logf("%s:\nours  exit %d trap %q stdout %q\nclang exit %d trap %q stdout %q",
				name, a.Exit, a.Trap, a.Stdout, b.Exit, b.Trap, b.Stdout)
		}
	}
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range causes {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v || top[i].v == top[j].v && top[i].k < top[j].k })
	for i, c := range top {
		if i == 40 {
			break
		}
		t.Logf("refused %4d  %s  (%s)", c.v, c.k, strings.Join(examples[c.k], ", "))
	}
	t.Logf("gcc torture: %d same as clang, %d different, %d refused by wasmgen, %d refused by the front end, of %d",
		pass, len(differ), len(files)-pass-len(differ)-frontRefused, frontRefused, len(files))
	for _, d := range differ {
		t.Errorf("different from clang: %s", d)
	}
	if pass < gccTortureFloor {
		t.Errorf("%d files the same as clang, the floor is %d", pass, gccTortureFloor)
	}
	checkSameList(t, fate)
	reportGap(t, fate, os.Getenv("CORACLE_ORACLE_REPORT"))
}

// reportGap reads a `coracle corpus --out` report and logs every file clang
// compiles that does not run the same here, grouped by what happened to it.
// That is the gap a wave can close: a refusal count also holds files clang
// refuses, and those can never be counted (the __builtin_shuffle files,
// for one, which clang does not know).
func reportGap(t *testing.T, fate map[string]string, report string) {
	t.Helper()
	if report == "" {
		return
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	byFate := map[string][]string{}
	compiled := 0
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.SplitN(line, "\t", 4)
		if len(f) < 2 || f[1] == "compile-fail" {
			continue
		}
		compiled++
		if v := fate[f[0]]; v != "same" {
			byFate[v] = append(byFate[v], f[0])
		}
	}
	if compiled == 0 {
		t.Fatalf("%s holds no file clang compiled: not a coracle corpus report", report)
	}
	var keys []string
	for k := range byFate {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := byFate[keys[i]], byFate[keys[j]]
		return len(a) > len(b) || len(a) == len(b) && keys[i] < keys[j]
	})
	n := 0
	for _, k := range keys {
		if k == "known difference" {
			// Each is in knownDifferent with its reason: not a gap a wave can close.
			t.Logf("known %3d  %s: %s", len(byFate[k]), k, strings.Join(byFate[k], " "))
			continue
		}
		n += len(byFate[k])
		t.Logf("gap %3d  %s: %s", len(byFate[k]), k, strings.Join(byFate[k], " "))
	}
	t.Logf("gap: %d of the %d files clang compiles do not run the same here (%d more are known differences, examined)",
		n, compiled, len(byFate["known difference"]))
}

// sameList holds, one per line, the torture files that ran the same as
// under clang. A count cannot show a file that stopped agreeing while
// another started (pr22061-2.c went from the same to refused in the
// builtins wave, and the count still rose); the list names each one.
const sameList = "testdata/gcc-torture-same.txt"

// checkSameList fails for each listed file that no longer runs the same as
// under clang, and names those that newly do. With CORACLE_WRITE_SAME=1 it
// writes the list from this run instead.
func checkSameList(t *testing.T, fate map[string]string) {
	t.Helper()
	var now []string
	for f, v := range fate {
		if v == "same" {
			now = append(now, f)
		}
	}
	sort.Strings(now)
	if os.Getenv("CORACLE_WRITE_SAME") == "1" {
		if err := os.WriteFile(sameList, []byte(strings.Join(now, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s: %d files", sameList, len(now))
		return
	}
	data, err := os.ReadFile(sameList)
	if err != nil {
		t.Fatalf("%v (write it with CORACLE_WRITE_SAME=1)", err)
	}
	listed := map[string]bool{}
	for _, f := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		listed[f] = true
		switch v, ok := fate[f]; {
		case !ok:
			t.Errorf("%s was the same as clang and is not in the corpus any more", f)
		case v != "same":
			t.Errorf("%s was the same as clang, now %s", f, v)
		}
	}
	for _, f := range now {
		if !listed[f] {
			t.Errorf("%s is the same as clang now and not in %s: write the list with CORACLE_WRITE_SAME=1", f, sameList)
		}
	}
}

// firstLine is the first line of a linker error without the temporary
// path, a stable label for counting.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	if i := strings.LastIndex(line, ".o: "); i >= 0 {
		line = line[i+len(".o: "):]
	}
	return line
}
