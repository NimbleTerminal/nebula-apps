// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package repo_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryGoFileNamesItsLicense(t *testing.T) {
	const header = "// Copyright (c) 2026 Neomantra Corp.\n// SPDX-License-Identifier: MIT\n"
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		if err == nil && !strings.HasPrefix(string(src), header) {
			t.Errorf("%s does not start with the license header", path)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatalf("read %d files: %v", files, err)
	}
}
