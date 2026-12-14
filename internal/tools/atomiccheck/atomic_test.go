package atomiccheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// funcStyle64 are the sync/atomic functions that take a pointer to a plain
// 64-bit integer.
var funcStyle64 = map[string]bool{
	"AddInt64": true, "AddUint64": true,
	"LoadInt64": true, "LoadUint64": true,
	"StoreInt64": true, "StoreUint64": true,
	"SwapInt64": true, "SwapUint64": true,
	"CompareAndSwapInt64": true, "CompareAndSwapUint64": true,
	"AndInt64": true, "AndUint64": true,
	"OrInt64": true, "OrUint64": true,
}

// TestNoFunctionStyle64BitAtomics: on 32-bit platforms (386, and the 32-bit
// ARM of the termux-armv7 release build) Go aligns an int64 or uint64 struct
// field to 4 bytes, and a 64-bit atomic on an address that is not 8-byte
// aligned panics: "unaligned 64-bit atomic operation". A P25 Phase 1 control
// channel stopped the daemon that way on its first frame (#1504). Only
// atomic.Int64 and atomic.Uint64 are always aligned, so production code uses
// those, and this test refuses the function-style calls (atomic.AddInt64(&x.n,
// 1) and the like) anywhere outside tests. Whether a given field happens to be
// aligned today depends on every field before it, which is why the rule is on
// the call and not on the layout.
func TestNoFunctionStyle64BitAtomics(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch name := d.Name(); {
			case path == root:
			case strings.HasPrefix(name, "."), name == "node_modules", name == "testdata", name == "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		atomicName := ""
		for _, imp := range f.Imports {
			if imp.Path.Value != `"sync/atomic"` {
				continue
			}
			atomicName = "atomic"
			if imp.Name != nil {
				atomicName = imp.Name.Name
			}
		}
		if atomicName == "" || atomicName == "_" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !funcStyle64[sel.Sel.Name] {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == atomicName {
				rel, _ := filepath.Rel(root, path)
				found = append(found, rel+":"+itoa(fset.Position(call.Pos()).Line)+": atomic."+sel.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Errorf("%s: use atomic.Int64 / atomic.Uint64 instead; a function-style 64-bit atomic panics on 32-bit platforms when its field is not 8-byte aligned (#1504)", f)
	}
}

// moduleRoot walks up from the test's directory to the directory holding
// go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
