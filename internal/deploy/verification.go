package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// runtimeScope identifies the Compose project and the release environment
// used to verify it. Infrastructure is shared, not a third application slot.
type runtimeScope struct {
    phase, project, slot string
}

func applicationScope(release Release, slot string) runtimeScope {
    return runtimeScope{"application",release.Project+"-"+slot,slot}
}

func infrastructureScope(release Release) runtimeScope {
    return runtimeScope{"infrastructure",release.Project+"-infrastructure","blue"}
}

type runtimeTarget struct {
    reference string
    requireHealth bool
}

// resolvedRuntimeTargets verifies the effective Compose model before an
// operation. Never use a tag, a different image, or a different project even
// if Compose itself considers the configuration valid.
func (c Controller) resolvedRuntimeTargets(ctx context.Context, root, compose string, release Release, scope runtimeScope, references map[string]string, complete bool) (map[string]runtimeTarget,error) {
    targets:=make(map[string]runtimeTarget,len(references))
    if compose==""{
        if len(references)!=0{return nil,errors.New("missing Compose source for declared images")}
        return targets,nil
    }
    if len(references)==0&&!complete{return nil,errors.New("missing lifecycle image reference")}
    model,err:=c.resolveComposeModel(ctx,root,compose,release,scope.slot,scope.phase)
    if err!=nil{return nil,err}
    if complete&&len(references)==0&&len(model.Services)==0{return targets,nil}
    if model.Name!=scope.project{
        return nil,fmt.Errorf("%s Compose project differs from the expected project identity",scope.phase)
    }
    if complete&&len(model.Services)!=len(references){
        return nil,fmt.Errorf("%s Compose service set differs from the declared image set",scope.phase)
    }
    for _,service:=range sortedKeys(references){
        reference:=references[service]
        declared,ok:=model.Services[service]
        expected,_,referenceErr:=parseImageReference(reference)
        effective,_,effectiveErr:=parseImageReference(declared.Image)
        if !ok||referenceErr!=nil||effectiveErr!=nil||effective!=expected{
            return nil,fmt.Errorf("%s service %s resolved image differs from the immutable release reference",scope.phase,service)
        }
        requireHealth:=scope.phase=="application"
        if h:=declared.Healthcheck;h!=nil&&!h.Disable&&(len(h.Test)==0||h.Test[0]!="NONE"){
            requireHealth=true
        }
        targets[service]=runtimeTarget{reference,requireHealth}
    }
    return targets,nil
}

// localImageID resolves the authorized OCI reference to its local image ID.
// It is used by running container verification and by one-off execution.
func (c Controller) localImageID(ctx context.Context,root string,release Release,scope runtimeScope,service,reference string)(string,error){
    if _,_,err:=parseImageReference(reference);err!=nil{return "",fmt.Errorf("service %s has no immutable release image",service)}
    imageID,err:=c.Runner.Output(ctx,root,c.environment(release,scope.slot),"docker","image","inspect","--format","{{.Id}}",reference)
    if err!=nil{
        failure:=safeFailure(ctx,scope.phase,"inspect_image","indeterminate","cannot verify the local immutable image",err)
        failure.Service=service
        return "",failure
    }
    imageID=strings.TrimSpace(imageID)
    if !validLocalImageID(imageID){
        return "",fmt.Errorf("service %s OCI digest did not resolve to a local immutable image ID",service)
    }
    return imageID,nil
}

// verifyApplicationContainers is used also by historical adoption, rollback
// and recovery. Their scope is the retained application slot, not the
// infrastructure shared by subsequent releases.
func (c Controller) verifyApplicationContainers(ctx context.Context, root, compose string, release Release, slot string) error {
    declared,err:=composeServices(compose)
    if err!=nil{return err}
    targets:=make(map[string]runtimeTarget,len(declared))
    for service:=range declared{
        targets[service]=runtimeTarget{release.Images[service],true}
    }
    return c.verifyRunningContainers(ctx,root,release,applicationScope(release,slot),targets)
}

// verifyRunningContainers shares the same identity and state checks for every
// release-managed running service. A declared probe must report healthy.
// Infrastructure with no declared probe may report none or healthy, never
// unhealthy, starting, or an unknown state.
func (c Controller) verifyRunningContainers(ctx context.Context,root string,release Release,scope runtimeScope,targets map[string]runtimeTarget)error{
    const inspection="{{.Image}}\t{{index .Config.Labels \"com.docker.compose.project\"}}\t{{index .Config.Labels \"com.docker.compose.service\"}}\t{{.State.Running}}\t{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}"
    for _,service:=range sortedKeys(targets){
        target:=targets[service]
        imageID,err:=c.localImageID(ctx,root,release,scope,service,target.reference)
        if err!=nil{return err}
        // Query actual containers by Compose identity, not by interpolating
        // a retained Compose file. This is the single verification path for
        // new and historical slots, and includes stopped containers.
        ids,err:=c.Runner.Output(ctx,root,c.environment(release,scope.slot),"docker","ps","-aq","--no-trunc","--filter","label=com.docker.compose.project="+scope.project,"--filter","label=com.docker.compose.service="+service,"--filter","label=com.docker.compose.oneoff=False")
        if err!=nil{return safeFailure(ctx,scope.phase,"list_service_containers","indeterminate","cannot verify the service containers",err)}
        if strings.TrimSpace(ids)==""{return fmt.Errorf("%s service %s is not running",scope.phase,service)}
        for _,id:=range strings.Fields(ids){
            actual,err:=c.Runner.Output(ctx,root,c.environment(release,scope.slot),"docker","inspect","--format",inspection,id)
            if err!=nil{
                failure:=safeFailure(ctx,scope.phase,"inspect_container","indeterminate","cannot verify the service container",err)
                failure.Service=service
                return failure
            }
            fields:=strings.Split(strings.TrimSpace(actual),"\t")
            if len(fields)!=5||fields[0]!=imageID||fields[1]!=scope.project||fields[2]!=service||fields[3]!="true"{
                return fmt.Errorf("%s service %s has a different image or slot identity, or is not running",scope.phase,service)
            }
            if fields[4]!="healthy"&&(target.requireHealth||fields[4]!="none"){
                return fmt.Errorf("%s service %s is not healthy",scope.phase,service)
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
