package main

import (
	"reflect"
	"strings"
	"testing"
)

const sampleDiff = `diff --git a/app/invoices/row.tsx b/app/invoices/row.tsx
index 1111111..2222222 100644
--- a/app/invoices/row.tsx
+++ b/app/invoices/row.tsx
@@ -10,4 +10,5 @@ export function Row() {
   return (
-    <span>Payment Failed</span>
+    <span>Payment failed</span>
+    <button>Retry payment</button>
   )
 }
@@ -40,2 +41,2 @@
--- a/not/a/file
+++ b/still/not/a/file
 const done = true
diff --git a/app/invoices/row.test.tsx b/app/invoices/row.test.tsx
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/app/invoices/row.test.tsx
@@ -0,0 +1,3 @@
+it('offers a retry on a failed row', () => {})
+test("hides the button while a retry runs", () => {})
+const helper = 1
\ No newline at end of file
diff --git a/jobs/old_retry.py b/jobs/old_retry.py
deleted file mode 100644
index 4444444..0000000
--- a/jobs/old_retry.py
+++ /dev/null
@@ -1,1 +0,0 @@
-MAX = 3
diff --git a/docs/old name.md b/docs/new name.md
similarity index 100%
rename from docs/old name.md
rename to docs/new name.md
diff --git a/logo.png b/logo.png
index 5555555..6666666 100644
Binary files a/logo.png and b/logo.png differ
`

func TestParseDiff(t *testing.T) {
	files := parseDiff(sampleDiff)
	type line struct {
		path, status, kind string
		added, removed     int
		hunks              int
	}
	var got []line
	for _, file := range files {
		got = append(got, line{file.Path, file.Status, file.Kind, file.Additions, file.Deletions, len(file.Hunks)})
	}
	want := []line{
		{"app/invoices/row.tsx", "modified", "source", 3, 2, 2},
		{"app/invoices/row.test.tsx", "added", "test", 3, 0, 1},
		{"jobs/old_retry.py", "removed", "source", 0, 1, 1},
		{"docs/new name.md", "renamed", "docs", 0, 0, 0},
		{"logo.png", "modified", "source", 0, 0, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("files:\n got %+v\nwant %+v", got, want)
	}
	// A removed line that reads like a file header stays a line of its hunk.
	second := files[0].Hunks[1].Lines
	if len(second) != 3 || second[0] != [2]string{"-", "-- a/not/a/file"} || second[1] != [2]string{"+", "++ b/still/not/a/file"} {
		t.Errorf("second hunk: %q", second)
	}
	if files[3].From != "docs/old name.md" {
		t.Errorf("renamed from %q", files[3].From)
	}
	if !files[4].Binary {
		t.Error("logo.png is not marked binary")
	}
	if want := []string{"offers a retry on a failed row", "hides the button while a retry runs"}; !reflect.DeepEqual(files[1].Cases, want) {
		t.Errorf("cases: %q", files[1].Cases)
	}
}

func TestFileKind(t *testing.T) {
	for name, want := range map[string]string{
		"src/components/Row.tsx":              "source",
		"src/components/Row.test.tsx":         "test",
		"src/components/__tests__/Row.tsx":    "test",
		"api/tests/test_invoices.py":          "test",
		"api/test_invoices.py":                "test",
		"jobs/retry_test.go":                  "test",
		"src/test-utils/fixtures.ts":          "fixture",
		"src/setupTests.ts":                   "fixture",
		"src/__snapshots__/Row.test.tsx.snap": "fixture",
		"package-lock.json":                   "generated",
		"go.sum":                              "generated",
		"db/migrations/2026_add_retries.py":   "migration",
		"README.md":                           "docs",
		"vite.config.ts":                      "config",
		".github/workflows/ci.yml":            "config",
		"jobs/retry_payment.py":               "source",
	} {
		if got := fileKind(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestDiffText(t *testing.T) {
	text := diffText(parseDiff(sampleDiff)[:1])
	if !strings.HasPrefix(text, "======== FILE app/invoices/row.tsx (modified)\n-------- HUNK @@ -10,4 +10,5 @@ export function Row() {\n   return (\n-    <span>Payment Failed</span>\n") {
		t.Errorf("diff text:\n%s", text)
	}
}
