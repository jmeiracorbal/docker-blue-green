package config

import (
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "strings"

    "gopkg.in/yaml.v3"
)

// ValidateSlotIsolation checks the effective application Compose contract, not
// just the output of init. A manually edited Compose must obey the same
// isolation requirements before it can be released.
func (cfg Document) ValidateSlotIsolation(root string) error {
    data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
    if err != nil { return fmt.Errorf("read application Compose: %w", err) }
    var doc struct {
        Name string `yaml:"name"`
        Services map[string]map[string]any `yaml:"services"`
        Volumes map[string]map[string]any `yaml:"volumes"`
    }
    if err := yaml.Unmarshal(data, &doc); err != nil { return fmt.Errorf("parse application Compose: %w", err) }
    if doc.Name != "${PROJECT_NAME}-${DEPLOYMENT_SLOT}" {
        return errors.New("application Compose must use name: ${PROJECT_NAME}-${DEPLOYMENT_SLOT} to isolate slots")
    }
    if len(doc.Services) == 0 { return errors.New("application Compose must define services") }
    for serviceName, service := range doc.Services {
        if !servicePattern.MatchString(serviceName) { return fmt.Errorf("invalid application Compose service %q", serviceName) }
        if value, ok := service["container_name"]; ok && value != nil {
            return fmt.Errorf("service %s: container_name prevents per-slot isolation", serviceName)
        }
        if value, ok := service["network_mode"]; ok && value != nil {
            return fmt.Errorf("service %s: network_mode bypasses managed slot networks", serviceName)
        }
        if value, ok := service["ports"]; ok && value != nil {
            return fmt.Errorf("service %s: published ports conflict across slots; route through Edge", serviceName)
        }
        if value, ok := service["pid"]; ok && value == "host" {
            return fmt.Errorf("service %s: host PID namespace is not slot-isolated", serviceName)
        }
        if value, ok := service["ipc"]; ok && value == "host" {
            return fmt.Errorf("service %s: host IPC namespace is not slot-isolated", serviceName)
        }
        if value, ok := service["privileged"]; ok && value == true {
            return fmt.Errorf("service %s: privileged containers are not supported by slot isolation", serviceName)
        }
        image, ok := service["image"].(string)
        if !ok || !slotImageReference(serviceName, image) {
            return fmt.Errorf("service %s: image must be supplied by the immutable release digest variable", serviceName)
        }
        health, ok := service["healthcheck"].(map[string]any)
        if !ok || health["disable"] == true || health["test"] == nil {
            return fmt.Errorf("service %s: an enabled healthcheck is required before traffic switching", serviceName)
        }
        switch test := health["test"].(type) {
        case string:
            if test == "" || test == "NONE" { return fmt.Errorf("service %s: healthcheck must execute a probe", serviceName) }
        case []any:
            if len(test) == 0 || test[0] == "NONE" { return fmt.Errorf("service %s: healthcheck must execute a probe", serviceName) }
        default:
            return fmt.Errorf("service %s: unsupported healthcheck test", serviceName)
        }
        mounts, _ := service["volumes"].([]any)
        for _, raw := range mounts {
            switch mount := raw.(type) {
            case string:
                parts := strings.Split(mount, ":")
                if len(parts) == 1 { continue } // Anonymous volume, scoped to the Compose project.
                if len(parts) < 2 || len(parts) > 3 { return fmt.Errorf("service %s: invalid volume mount",serviceName) }
                source := parts[0]
                readOnly := len(parts) == 3 && strings.Contains(parts[2], "ro")
                if isBindSource(source) {
                    if !readOnly { return fmt.Errorf("service %s: writable host bind mount crosses slots",serviceName) }
                } else if volumeIsShared(doc.Volumes, source) {
                    return fmt.Errorf("service %s: shared named volume %q crosses slots",serviceName,source)
                }
            case map[string]any:
                kind, _ := mount["type"].(string)
                source, _ := mount["source"].(string)
                readOnly := mount["read_only"] == true
                if kind == "bind" {
                    if !readOnly { return fmt.Errorf("service %s: writable host bind mount crosses slots",serviceName) }
                } else if kind == "volume" || kind == "" {
                    if source != "" && volumeIsShared(doc.Volumes,source) {
                        return fmt.Errorf("service %s: shared named volume %q crosses slots",serviceName,source)
                    }
                } else {
                    return fmt.Errorf("service %s: unsupported volume mount type %q",serviceName,kind)
                }
            default:
                return fmt.Errorf("service %s: invalid volume mount",serviceName)
            }
        }
    }
    return nil
}

// The application must not accidentally run an unpinned service omitted by the
// publishing matrix. Each Compose service gets exactly one release image.
func (cfg Document) ValidateReleaseImages(root string, images map[string]string) error {
    data, err := os.ReadFile(filepath.Join(root,"deploy","compose.yml"))
    if err != nil { return err }
    var doc struct { Services map[string]any `yaml:"services"` }
    if err := yaml.Unmarshal(data,&doc); err != nil { return err }
    built, err := InfrastructureBuildServices(root)
    if err != nil { return err }
    for service := range doc.Services {
        if _, ok := images[service]; !ok { return fmt.Errorf("application service %q has no immutable release image",service) }
    }
    for service := range built {
        if _, ok := images[service]; !ok { return fmt.Errorf("infrastructure service %q has no immutable release image",service) }
    }
    if len(doc.Services)+len(built) != len(images) {
        return fmt.Errorf("release image count (%d) differs from application and built infrastructure service count (%d)",len(images),len(doc.Services)+len(built))
    }
    return nil
}

// ValidateRetainedReleaseImages checks that a committed release still carries
// an immutable image for every application service. Images of built
// infrastructure services are allowed but not required, because releases
// committed before those images were released never had them.
func (cfg Document) ValidateRetainedReleaseImages(root string, images map[string]string) error {
    data, err := os.ReadFile(filepath.Join(root,"deploy","compose.yml"))
    if err != nil { return err }
    var doc struct { Services map[string]any `yaml:"services"` }
    if err := yaml.Unmarshal(data,&doc); err != nil { return err }
    built, err := InfrastructureBuildServices(root)
    if err != nil { return err }
    for service := range doc.Services {
        if _, ok := images[service]; !ok { return fmt.Errorf("application service %q has no immutable release image",service) }
    }
    for service := range images {
        _, application := doc.Services[service]
        if !application && !built[service] {
            return fmt.Errorf("release image %q matches no application or built infrastructure service",service)
        }
    }
    return nil
}

func slotImageReference(service, value string) bool {
    name := strings.ToUpper(strings.ReplaceAll(service,"-","_")) + "_IMAGE"
    valid := []string{name}
    if service == "app" { valid = append(valid,"APPLICATION_IMAGE") } // CLI's no-source scaffold.
    for _, v := range valid {
        if value == "${"+v+"}" || value == "${"+v+":?}" { return true }
        if strings.HasPrefix(value,"${"+v+":?") && strings.HasSuffix(value,"}") {
            return !strings.ContainsAny(value, "\r\n")
        }
    }
    return false
}

func isBindSource(source string) bool {
    return strings.HasPrefix(source,"/") || strings.HasPrefix(source,".") || strings.HasPrefix(source,"~")
}

func volumeIsShared(defs map[string]map[string]any, name string) bool {
    def, ok := defs[name]
    if !ok { return false }
    return def["external"] == true || def["name"] != nil
}
