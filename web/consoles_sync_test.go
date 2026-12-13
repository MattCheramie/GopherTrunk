package web

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The four sibling consoles (Config Builder, Signal Lab, RF Scope, Crypto Lab)
// are separate npm packages with no shared source, so the code they have in
// common is copied into each. These copies must stay the same file: a fix
// applied to one console and not the others is exactly the kind of defect
// that goes unnoticed, and RF Scope has no test runner of its own, so its copy
// of mount.ts is only as tested as it is identical to the tested ones.
//
// mount.ts is where each console finds the root of the server behind it
// (issue #1472: the daemon served under a reverse-proxy path prefix).
func TestSiblingConsoleCopiesAreIdentical(t *testing.T) {
	consoles := []string{"configbuilder", "siglab", "rfscope", "cryptolab"}
	for _, tc := range []struct {
		file string
		in   []string
	}{
		{file: "mount.ts", in: consoles},
		{file: "ConsoleNav.tsx", in: consoles},
		// RF Scope has no test runner, so no copy of the test.
		{file: "mount.test.ts", in: []string{"configbuilder", "siglab", "cryptolab"}},
	} {
		var first []byte
		for i, c := range tc.in {
			path := filepath.Join(c, "src", tc.file)
			got, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("%s: %v", path, err)
				continue
			}
			if i == 0 {
				first = got
				continue
			}
			if !bytes.Equal(got, first) {
				t.Errorf("%s differs from %s: these files are copies and must be changed together",
					path, filepath.Join(tc.in[0], "src", tc.file))
			}
		}
	}
}
