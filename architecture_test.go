package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestDataAndServiceLayerDecoupledFromUI enforces strict separation:
// all data, indicator, scanner, backtest, AI, monitor, storage, notify, and config packages
// must NEVER import Keel or internal/ui packages.
func TestDataAndServiceLayerDecoupledFromUI(t *testing.T) {
	backendDirs := []string{
		"internal/ai",
		"internal/backtest",
		"internal/config",
		"internal/indicator",
		"internal/livetrade",
		"internal/market",
		"internal/monitor",
		"internal/notify",
		"internal/portfolio",
		"internal/scanner",
		"internal/storage",
	}

	fset := token.NewFileSet()
	for _, dir := range backendDirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				if strings.HasPrefix(p, "github.com/dyike/keel") || strings.Contains(p, "/internal/ui") {
					t.Errorf("layer violation: %s imports UI package %q", path, p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
}
