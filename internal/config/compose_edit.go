package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const applicationComposePath = "deploy/compose.yml"
const infrastructureComposePath = "deploy/infrastructure/compose.yml"

// ComposeEdit holds the proposed Compose documents. All transformations
// operate on these buffers, so environment declarations and ingress cannot
// overwrite each other or mutate the working tree before validation.
type ComposeEdit struct {
	root string
	application, infrastructure []byte
	originalApplication, originalInfrastructure []byte
}

func ReadComposeEdit(root string) (*ComposeEdit, error) {
	app, err := os.ReadFile(filepath.Join(root, applicationComposePath))
	if err != nil { return nil, fmt.Errorf("read application Compose: %w", err) }
	infra, err := readInfrastructure(root)
	if err != nil { return nil, err }
	return &ComposeEdit{
		root: root,
		application: app, originalApplication: app,
		infrastructure: infra, originalInfrastructure: infra,
	}, nil
}

func (e *ComposeEdit) AttachEdgeService(service string) error {
	updated, err := attachEdgeService(e.application, service)
	if err == nil { e.application = updated }
	return err
}

func (e *ComposeEdit) SetIngress(routes []Route) error {
	updated, err := withIngress(e.application, routes)
	if err == nil { e.application = updated }
	return err
}

func (e *ComposeEdit) Validate(cfg Document) error {
	if err := cfg.validateApplicationServices(e.application, e.infrastructure); err != nil {
		return err
	}
	_, err := cfg.declaredReleaseServices(e.application, e.infrastructure)
	return err
}

func (e *ComposeEdit) Updates() []FileUpdate {
	updates := []FileUpdate{{Path: applicationComposePath, Original: e.originalApplication, Data: e.application}}
	if e.originalInfrastructure != nil {
		updates = append(updates, FileUpdate{Path: infrastructureComposePath, Original: e.originalInfrastructure, Data: e.infrastructure})
	} else {
		updates = append(updates, FileUpdate{Path: infrastructureComposePath, ExpectAbsent: true})
	}
	return updates
}

// ProjectEdit derives the document and its routes from the same bytes used
// as the expected originals in the file transaction. No contract is re-read
// between parsing and preparing its replacement.
type ProjectEdit struct {
	Document Document
	Compose *ComposeEdit
	originalDocument []byte
}

func ReadProjectEdit(root string) (*ProjectEdit, error) {
	data, err := readDocument(root)
	if err != nil { return nil, err }
	compose, err := ReadComposeEdit(root)
	if err != nil { return nil, err }
	document, err := parseProject(data, compose.originalApplication)
	if err != nil { return nil, err }
	return &ProjectEdit{Document: document, Compose: compose, originalDocument: data}, nil
}

// UpgradeContract prepares an explicit working-tree upgrade. Older releases
// inferred infrastructure execution mode from hooks; that intent cannot be
// recovered from a historical working tree without an operator decision.
func (e *ProjectEdit) UpgradeContract() error {
	if e.Document.Version == CurrentVersion { return nil }
	if e.Document.Version != historicalVersion { return e.Document.RequireCurrentVersion() }
	if lifecycle := e.Document.Lifecycle; lifecycle != nil {
		names, err := infrastructureServiceNames(e.Compose.infrastructure)
		if err != nil { return err }
		for _, step := range append(append([]LifecycleStep(nil), lifecycle.BeforeStart...), lifecycle.BeforeSwitch...) {
			if names[step.Service] {
				return fmt.Errorf("review infrastructure service %q execution mode, set version: %d and declare lifecycle.one_off_services for one-off tasks before configure", step.Service, CurrentVersion)
			}
		}
	}
	e.Document.Version = CurrentVersion
	return nil
}

func (e *ProjectEdit) Updates() ([]FileUpdate, error) {
	if err := e.Document.RequireCurrentVersion(); err != nil { return nil, err }
	if err := e.Document.Validate(false); err != nil { return nil, err }
	data, err := yaml.Marshal(e.Document)
	if err != nil { return nil, err }
	return append(e.Compose.Updates(), FileUpdate{
		Path: "deploy/bluegreen.yml", Original: e.originalDocument, Data: data,
	}), nil
}
