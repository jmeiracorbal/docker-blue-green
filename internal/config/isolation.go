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
    return cfg.validateSlotIsolation(root,false)
}

// ValidateHistoricalSlotIsolation reads an authenticated historical bundle.
// The original scaffold variable is accepted solely as historical evidence;
// it is never injected into the environment of a new Compose execution.
func (cfg Document) ValidateHistoricalSlotIsolation(root string) error {
    return cfg.validateSlotIsolation(root,true)
}

func (cfg Document) validateSlotIsolation(root string,historical bool) error {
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
        validImage:=ok&&slotImageReference(serviceName,image)
        if historical&&ok&&serviceName=="app"&&requiredImageVariable("APPLICATION_IMAGE",image){validImage=true}
        if !validImage {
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

// ValidateReleaseImages requires exactly the image set declared by the
// versioned contract, including all release-managed infrastructure services.
func (cfg Document) ValidateReleaseImages(root string, images map[string]string) error {
    services, err := cfg.releaseServices(root)
    if err != nil { return err }
    for service, kind := range services {
        if _, ok := images[service]; !ok {
            return fmt.Errorf("%s service %q has no immutable release image", kind, service)
        }
    }
    for service := range images {
        if _, ok := services[service]; !ok {
            return fmt.Errorf("release image %q matches no declared release-managed service", service)
        }
    }
    return nil
}

func slotImageReference(service, value string) bool {
    name := strings.ToUpper(strings.ReplaceAll(service,"-","_")) + "_IMAGE"
    return requiredImageVariable(name,value)
}

func requiredImageVariable(name,value string)bool{
    if value=="${"+name+"}"||value=="${"+name+":?}"{return true}
    return strings.HasPrefix(value,"${"+name+":?")&&strings.HasSuffix(value,"}")&&!strings.ContainsAny(value,"\r\n")
}

func isBindSource(source string) bool {
    return strings.HasPrefix(source,"/") || strings.HasPrefix(source,".") || strings.HasPrefix(source,"~")
}

func volumeIsShared(defs map[string]map[string]any, name string) bool {
    def, ok := defs[name]
    if !ok { return false }
    return def["external"] == true || def["name"] != nil
}
