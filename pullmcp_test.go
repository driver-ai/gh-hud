package main

import "testing"

// Source comes before tests, and what does not fit is named.
func TestReadingOrderAndFit(t *testing.T) {
	files := parseDiff(sampleDiff)
	text := diffText(files[:1])
	ordered := readingOrder(files)
	if ordered[len(ordered)-1].Path != "app/invoices/row.test.tsx" {
		t.Errorf("tests should come last: %s", ordered[len(ordered)-1].Path)
	}
	shown, left := fitDiff(ordered, len(text)+10)
	if shown != text || len(left) != len(files)-1 {
		t.Errorf("fit: %d characters shown, left out %q", len(shown), left)
	}
}
