package config

import (
	"fmt"
	"os"
	"path/filepath"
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
	return validateInfrastructureServices(e.infrastructure)
}

func (e *ComposeEdit) Updates() []FileUpdate {
	updates := []FileUpdate{{Path: applicationComposePath, Original: e.originalApplication, Data: e.application}}
	if e.originalInfrastructure != nil {
		updates = append(updates, FileUpdate{Path: infrastructureComposePath, Original: e.originalInfrastructure, Data: e.infrastructure})
	}
	return updates
}
