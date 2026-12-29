package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jmeiracorbal/docker-blue-green/internal/config"
)

func validateRetainedSecrets(root, source string, cfg config.Document, release Release, slot, revision, overlay string) error {
	manifest, enabled := cfg.Secrets()
	if !enabled {
		if revision != "" || overlay != "" {
			return errors.New("retained contract omits persisted secret references")
		}
		return nil
	}
	if revision == "" {
		return errors.New("retained contract requires a retained secret revision")
	}
	dir := filepath.Join(root, ".bluegreen", "secrets", slot, revision)
	want := filepath.Join(dir, "compose.json")
	if overlay != want {
		return errors.New("persisted secret overlay is not the expected retained snapshot")
	}
	checkRegular := func(path string) error {
		info, err := os.Lstat(path)
		if err != nil {
			return errors.New("required retained secret snapshot file is unavailable")
		}
		if !info.Mode().IsRegular() {
			return errors.New("retained secret snapshot is not a regular file")
		}
		return nil
	}
	if err := checkRegular(want); err != nil {
		return err
	}
	// Validate the retained delivery, not the current OpenBao values.
	appEnv,err:=retainedEnvironment(want)
	if err!=nil{return err}
	built,err:=config.InfrastructureBuildServices(source)
	if err!=nil{return err}
	for _,ref:=range manifest.Secrets {
		_,released:=release.Images[ref.Service]
		app:=released && !built[ref.Service]
		if ref.Environment!=""{
			env:=appEnv
			if !app{
				env,err=retainedEnvironment(filepath.Join(dir,"infrastructure.json"))
				if err!=nil{return err}
			}
			if _,ok:=env[ref.Service].Environment[ref.Environment];!ok{return errors.New("retained environment reference is missing")}
			continue
		}
		if !app{return errors.New("retained file secret targets an unknown application service")}
		if err:=checkRegular(filepath.Join(dir,ref.Service,ref.Name));err!=nil{return err}
	}
	return nil
}

type retainedService struct{Environment map[string]string `json:"environment"`}
func retainedEnvironment(path string)(map[string]retainedService,error){
	info,err:=os.Lstat(path)
	if err!=nil||!info.Mode().IsRegular()||info.Mode().Perm()!=0600{return nil,errors.New("unsafe retained environment overlay")}
	raw,err:=os.ReadFile(path)
	if err!=nil{return nil,errors.New("retained environment overlay unavailable")}
	var doc struct{Services map[string]retainedService `json:"services"`}
	if err:=json.Unmarshal(raw,&doc);err!=nil||doc.Services==nil{return nil,errors.New("invalid retained environment overlay")}
	return doc.Services,nil
}

// Only read-only Compose ps and Docker inspect calls are permitted here.
// Every transition and migration verifies the expected slot, service identity,
// local immutable OCI image ID, running state and health.
func (c Controller) verifyReleaseContainers(ctx context.Context, root, compose string, release Release, slot, overlay string) error {
	c.SecretOverlay = overlay
	// Built infrastructure services are in the release but not in this Compose.
	declared, err := composeServices(compose)
	if err != nil {
		return err
	}
	services := make([]string, 0, len(release.Images))
	for service := range release.Images {
		if declared[service] {
			services = append(services, service)
		}
	}
	sort.Strings(services)
	const inspection = "{{.Image}}\t{{index .Config.Labels \"com.docker.compose.project\"}}\t{{index .Config.Labels \"com.docker.compose.service\"}}\t{{.State.Running}}\t{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}"
	for _, service := range services {
		ids, err := c.output(ctx, root, compose, release, slot, "ps", "-q", service)
		if err != nil {
			return err
		}
		if strings.TrimSpace(ids) == "" {
			return fmt.Errorf("service %s is not running", service)
		}
		imageID, err := c.Runner.Output(ctx, root, c.environment(release, slot), "docker", "image", "inspect", "--format", "{{.Id}}", release.Images[service])
		if err != nil {
			failure := safeFailure(ctx, "application", "inspect_image", "indeterminate", "cannot verify the local immutable image", err)
			failure.Service = service
			return failure
		}
		if !strings.HasPrefix(imageID, "sha256:") || !bundleIDPattern.MatchString(strings.TrimPrefix(imageID, "sha256:")) {
			return errors.New("OCI digest did not resolve to a local immutable image ID")
		}
		want := strings.Join([]string{imageID, release.Project + "-" + slot, service, "true", "healthy"}, "\t")
		for _, id := range strings.Fields(ids) {
			actual, err := c.Runner.Output(ctx, root, c.environment(release, slot), "docker", "inspect", "--format", inspection, id)
			if err != nil {
				failure := safeFailure(ctx, "application", "inspect_container", "indeterminate", "cannot verify the service container", err)
				failure.Service = service
				return failure
			}
			if strings.TrimSpace(actual) != want {
				return fmt.Errorf("service %s has a different image or slot identity, or is not healthy", service)
			}
		}
	}
	return nil
}

// composeServices names the services declared by one Compose file.
func composeServices(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var model struct {
		Services map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &model); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	names := make(map[string]bool, len(model.Services))
	for name := range model.Services {
		names[name] = true
	}
	return names, nil
}
