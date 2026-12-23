package config

import (
	"bytes"
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

const (
	edgeNetwork           = "bluegreen"
	infrastructureNetwork = "infrastructure"
)

// attachEdgeService prepares an in-memory Compose update without touching files.
// The service retains its existing network memberships.
func attachEdgeService(original []byte, service string) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil {
		return nil, fmt.Errorf("parse application Compose: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("Compose must be a YAML mapping")
	}
	top := document.Content[0]

	services := mappingValue(top, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, errors.New("application Compose has no services")
	}
	svc := mappingValue(services, service)
	if svc == nil {
		return nil, fmt.Errorf("route refers to an unknown application service %q", service)
	}
	if svc.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("service %s must be a mapping", service)
	}
	if mappingValue(svc, "network_mode") != nil {
		return nil, fmt.Errorf("service %s uses network_mode and cannot join the Edge network", service)
	}
	if validateApplicationIngressNetwork(original, service) == nil {
		return original, nil
	}

	declared := mappingValue(top, "networks")
	if declared == nil {
		declared = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		top.Content = append(top.Content, scalar("networks"), declared)
	}
	if declared.Kind != yaml.MappingNode {
		return nil, errors.New("networks must be a mapping")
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
				return nil, fmt.Errorf("service %s has an unsupported network definition", service)
			}
			setMapping(converted, item.Value, nullNode())
		}
		setMapping(svc, "networks", converted)
		attached = converted
	case attached.Kind != yaml.MappingNode:
		return nil, fmt.Errorf("service %s has an unsupported network definition", service)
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
		return nil, fmt.Errorf("service %s has unsupported network aliases", service)
	}
	for _, existing := range aliases.Content {
		if existing.Value == alias {
			return marshalCompose(original, &document)
		}
	}
	aliases.Content = append(aliases.Content, quoted(alias))
	return marshalCompose(original, &document)
}

func marshalCompose(original []byte, document *yaml.Node) ([]byte, error) {
	updated, err := yaml.Marshal(document)
	if err != nil { return nil, err }
	if bytes.Equal(bytes.TrimSpace(updated), bytes.TrimSpace(original)) {
		return original, nil
	}
	return updated, nil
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
