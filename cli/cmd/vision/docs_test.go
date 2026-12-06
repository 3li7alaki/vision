// Ties the command lists in AGENTS.md and README.md to usageText, so a command added or
// changed in the binary fails here until both docs say so.
package main

import (
	"os"
	"strings"
	"testing"
)

func usageLines() []string {
	segments := strings.Split(strings.TrimPrefix(usageText, "usage: "), " | vision ")
	for i := 1; i < len(segments); i++ {
		segments[i] = "vision " + segments[i]
	}
	return segments
}

func fencedBlockAfter(t *testing.T, path, heading string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("%s has no %q heading", path, heading)
	}
	_, rest, ok = strings.Cut(rest, "```bash\n")
	if !ok {
		t.Fatalf("%s has no bash block under %q", path, heading)
	}
	block, _, _ := strings.Cut(rest, "```")
	return strings.Split(strings.TrimRight(block, "\n"), "\n")
}

func TestAgentsSurfaceIsUsageText(t *testing.T) {
	got := fencedBlockAfter(t, "../../../AGENTS.md", "## Surface")
	want := usageLines()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("AGENTS.md ## Surface drifted from usageText.\nwant:\n%s\ngot:\n%s",
			strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
}

func TestReadmeListsEveryCommand(t *testing.T) {
	block := fencedBlockAfter(t, "../../../README.md", "## Commands")
	for _, line := range usageLines() {
		name := line
		if i := strings.IndexAny(line, "<["); i > 0 {
			name = strings.TrimSpace(line[:i])
		}
		name, _, _ = strings.Cut(name, " |")
		found := false
		for _, row := range block {
			if row == name || strings.HasPrefix(row, name+" ") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("README.md ## Commands has no row for %q", name)
		}
	}
}
