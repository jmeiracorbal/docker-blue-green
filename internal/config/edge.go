package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const (
	edgeNetwork           = "bluegreen"
	infrastructureNetwork = "infrastructure"
)

// AttachEdgeService makes an application service reachable from the shared
// Edge by joining the managed network with its slot-aware alias, which is what
// a public route requires. It edits only that service and the top-level
// networks entry, preserving every other node, and does nothing when the
// service is already attached.
//
// A service without explicit networks is on the implicit default network, so
// that membership is written out (as bluegreen init does), together with the
// project infrastructure network when the Compose file declares it.
func AttachEdgeService(root, service string) error {
	path := filepath.Join(root, "deploy", "compose.yml")
	original, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read application Compose: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil {
		return fmt.Errorf("parse application Compose: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("Compose must be a YAML mapping")
	}
	top := document.Content[0]

	services := mappingValue(top, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return errors.New("application Compose has no services")
	}
	svc := mappingValue(services, service)
	if svc == nil {
		return fmt.Errorf("route refers to an unknown application service %q", service)
	}
	if svc.Kind != yaml.MappingNode {
		return fmt.Errorf("service %s must be a mapping", service)
	}
	if mappingValue(svc, "network_mode") != nil {
		return fmt.Errorf("service %s uses network_mode and cannot join the Edge network", service)
	}

	declared := mappingValue(top, "networks")
	if declared == nil {
		declared = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		top.Content = append(top.Content, scalar("networks"), declared)
	}
	if declared.Kind != yaml.MappingNode {
		return errors.New("networks must be a mapping")
	}
	if mappingValue(declared, edgeNetwork) == nil {
		setMapping(declared, edgeNetwork, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			scalar("name"), quoted("${DEPLOY_NETWORK}"),
			scalar("external"), {Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
		}})
	}

	attached := mappingValue(svc, "networks")
	switch {
	case attached == nil:
		attached = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapping(attached, "default", nullNode())
		if mappingValue(declared, infrastructureNetwork) != nil {
			setMapping(attached, infrastructureNetwork, nullNode())
		}
		setMapping(svc, "networks", attached)
	case attached.Kind == yaml.SequenceNode:
		converted := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, item := range attached.Content {
			if item.Kind != yaml.ScalarNode {
				return fmt.Errorf("service %s has an unsupported network definition", service)
			}
			setMapping(converted, item.Value, nullNode())
		}
		setMapping(svc, "networks", converted)
		attached = converted
	case attached.Kind != yaml.MappingNode:
		return fmt.Errorf("service %s has an unsupported network definition", service)
	}

	alias := "${PROJECT_NAME}-${DEPLOYMENT_SLOT}-" + service
	entry := mappingValue(attached, edgeNetwork)
	if entry == nil || entry.Kind != yaml.MappingNode {
		entry = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapping(attached, edgeNetwork, entry)
	}
	aliases := mappingValue(entry, "aliases")
	if aliases == nil {
		aliases = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		setMapping(entry, "aliases", aliases)
	}
	if aliases.Kind != yaml.SequenceNode {
		return fmt.Errorf("service %s has unsupported network aliases", service)
	}
	for _, existing := range aliases.Content {
		if existing.Value == alias {
			return saveIfChanged(path, original, &document)
		}
	}
	aliases.Content = append(aliases.Content, quoted(alias))
	return saveIfChanged(path, original, &document)
}

func saveIfChanged(path string, original []byte, document *yaml.Node) error {
	updated, err := yaml.Marshal(document)
	if err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(updated), bytes.TrimSpace(original)) {
		return nil
	}
	return atomicYAML(path, updated)
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func setMapping(mapping *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, scalar(key), value)
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func quoted(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle}
}

func nullNode() *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"} }
