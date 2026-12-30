package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	pageName  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	localLink = regexp.MustCompile(`\]\(([A-Za-z0-9_-]+)(?:#[A-Za-z0-9_-]+)?\)`)
	fence     = regexp.MustCompile("(?m)^```")
)

func validate(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	pages := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || filepath.Ext(name) != ".md" || !pageName.MatchString(strings.TrimSuffix(name, ".md")) {
			return fmt.Errorf("unexpected wiki entry: %s", name)
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return err
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			return fmt.Errorf("empty wiki page: %s", name)
		}
		pages[strings.TrimSuffix(name, ".md")] = string(data)
	}
	for _, name := range []string{"Home", "_Sidebar", "_Footer"} {
		if _, ok := pages[name]; !ok {
			return fmt.Errorf("missing wiki page: %s", name)
		}
	}
	indexed := map[string]bool{}
	for _, match := range localLink.FindAllStringSubmatch(pages["_Sidebar"], -1) {
		indexed[match[1]] = true
	}
	for name, content := range pages {
		if name != "_Sidebar" && name != "_Footer" && !indexed[name] {
			return fmt.Errorf("wiki page %s is missing from sidebar", name)
		}
		if len(fence.FindAllString(content, -1))%2 != 0 {
			return fmt.Errorf("unbalanced Markdown fences: %s", name)
		}
		for _, match := range localLink.FindAllStringSubmatch(content, -1) {
			if _, ok := pages[match[1]]; !ok {
				return fmt.Errorf("wiki page %s links to missing page %s", name, match[1])
			}
		}
	}
	fmt.Printf("Validated %d wiki pages.\n", len(pages))
	return nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: wiki DIRECTORY")
		os.Exit(2)
	}
	if err := validate(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
