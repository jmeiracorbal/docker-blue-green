// Package testfixture provides fixture setup for repository tests.
// It is imported only by test files, never by the CLI.
package testfixture

import (
	"os"
	"path/filepath"

	"github.com/jmeiracorbal/docker-blue-green/internal/config"
	"gopkg.in/yaml.v3"
)

func WriteDocument(root string, document config.Document) error {
	if err := document.Validate(false); err != nil { return err }
	data, err := yaml.Marshal(document)
	if err != nil { return err }
	path := config.Path(root)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil { return err }
	return os.WriteFile(path, data, 0644)
}

func SetIngress(root string, routes []config.Route) error {
	edit, err := config.ReadComposeEdit(root)
	if err != nil { return err }
	if err := edit.SetIngress(routes); err != nil { return err }
	prepared, err := config.PrepareFileUpdates(root, edit.Updates())
	if err != nil { return err }
	defer prepared.Close()
	return prepared.Commit()
}
