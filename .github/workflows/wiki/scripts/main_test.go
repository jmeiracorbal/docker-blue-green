package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wikiFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string]string{
		"Home.md": "# Home\n[Architecture](Architecture)\n",
		"Architecture.md": "# Architecture\n[Home](Home)\n",
		"_Sidebar.md": "[Home](Home)\n[Architecture](Architecture)\n",
		"_Footer.md": "[Home](Home)\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestValidWiki(t *testing.T) {
	if err := validate(wikiFixture(t)); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidWiki(t *testing.T) {
	for _, tc := range []struct {
		name, file, content, want string
	}{
		{"missing link", "Home.md", "[Missing](Missing)", "missing page Missing"},
		{"unindexed page", "_Sidebar.md", "[Home](Home)", "missing from sidebar"},
		{"unbalanced fence", "Home.md", "```mermaid\n", "unbalanced"},
		{"unexpected file", "old.txt", "obsolete", "unexpected wiki entry"},
		{"empty page", "Home.md", "  ", "empty wiki page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := wikiFixture(t)
			if err := os.WriteFile(filepath.Join(root, tc.file), []byte(tc.content), 0644); err != nil {
				t.Fatal(err)
			}
			if err := validate(root); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
