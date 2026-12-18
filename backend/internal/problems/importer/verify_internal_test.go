package importer

import (
	"slices"
	"testing"
)

func TestDiffRows_ReportsMissingExtraAndChangedRows(t *testing.T) {
	key := func(f fileRow) (string, string) { return f.path + " (" + f.variant + ")", f.content }
	want := []fileRow{
		{"a.py", "as-is", "A"},
		{"b.py", "as-is", "B"},
		{"c.py", "stripped", "C"},
	}
	got := []fileRow{
		{"a.py", "as-is", "A"},       // same
		{"b.py", "as-is", "changed"}, // content differs
		{"d.py", "as-is", "D"},       // not in the JSON
	} // c.py (stripped) missing

	diffs := diffRows("file", got, want, key)
	wantDiffs := []string{
		"file b.py (as-is) content differs",
		"file c.py (stripped) missing",
		"file d.py (as-is) not in the JSON",
	}
	if !slices.Equal(diffs, wantDiffs) {
		t.Errorf("diffs = %q\nwant    %q", diffs, wantDiffs)
	}
	if d := diffRows("file", want, want, key); len(d) != 0 {
		t.Errorf("identical rows reported diffs: %q", d)
	}
}
