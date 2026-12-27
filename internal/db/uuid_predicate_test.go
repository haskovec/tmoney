package db_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// castPredicate matches a comparison of a column cast to text, on either side
// of the operator.
var castPredicate = regexp.MustCompile(`(?i)CAST\([a-z_.]+ AS VARCHAR\)\s*(=|<>|!=|(NOT )?IN\b)|(=|<>)\s*CAST\([a-z_.]+ AS VARCHAR\)`)

// TestNoCastInPredicates pins that no query compares a cast of an id column.
// `CAST(id AS VARCHAR) = ?` hides the column from the index and turns each id
// of the table into text; `id = CAST(? AS UUID)` does not.
func TestNoCastInPredicates(t *testing.T) {
	t.Parallel()
	files := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, at := range castPredicate.FindAllIndex(src, -1) {
			line := 1 + strings.Count(string(src[:at[0]]), "\n")
			t.Errorf("%s:%d: %s: compare the column itself with CAST(? AS UUID)", path, line, src[at[0]:at[1]])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("the walk read %d files, so it checks nothing", files)
	}
}
