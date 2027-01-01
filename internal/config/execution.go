package config

import (
    "fmt"
    "os"
    "path/filepath"
    "sort"
    "strings"

    "gopkg.in/yaml.v3"
)

// ExecutionPlan is derived from the contract before any deployment mutation.
// Build ownership selects immutable images; only explicit declarations select
// one-off execution. A lifecycle hook never changes a service's startup mode.
type ExecutionPlan struct {
    ApplicationImages []string
    InfrastructureImages []string
    ExternalInfrastructureImages []string
    PersistentInfrastructure []string
    OneOffInfrastructure []string
    InfrastructureHooks map[string]bool
}

func (cfg Document) ExecutionPlan(root string) (ExecutionPlan, error) {
    app, err := os.ReadFile(filepath.Join(root, applicationComposePath))
    if err != nil { return ExecutionPlan{}, err }
    infra, err := readInfrastructure(root)
    if err != nil { return ExecutionPlan{}, err }
    return cfg.executionPlan(app, infra)
}

func (cfg Document) executionPlan(app, infra []byte) (ExecutionPlan, error) {
    var plan ExecutionPlan
    owned, err := cfg.declaredReleaseServices(app, infra)
    if err != nil { return plan, err }
    names, err := infrastructureServiceNames(infra)
    if err != nil { return plan, err }
    plan.InfrastructureHooks = map[string]bool{}
    for name, kind := range owned {
        if kind == "infrastructure" {
            plan.InfrastructureImages = append(plan.InfrastructureImages, name)
            plan.InfrastructureHooks[name] = true
        } else {
            plan.ApplicationImages=append(plan.ApplicationImages,name)
        }
    }
    sort.Strings(plan.ApplicationImages)
    sort.Strings(plan.InfrastructureImages)
    once := map[string]bool{}
    hooks := map[string]bool{}
    if cfg.Lifecycle != nil {
        for _, step := range append(append([]LifecycleStep(nil),cfg.Lifecycle.BeforeStart...),cfg.Lifecycle.BeforeSwitch...) {
            if _, ok := owned[step.Service]; !ok {
                return plan, fmt.Errorf("lifecycle service %q has no declared immutable release image", step.Service)
            }
            hooks[step.Service] = true
        }
        for _, name := range cfg.Lifecycle.OneOffServices {
            if once[name] || !plan.InfrastructureHooks[name] || !hooks[name] {
                return plan, fmt.Errorf("one-off service %q must be unique, release-managed infrastructure with a lifecycle operation", name)
            }
            once[name] = true
        }
    }
    for _, route := range cfg.Routes {
        if route.Shared && once[route.Service] {
            return plan, fmt.Errorf("one-off service %q cannot expose persistent ingress",route.Service)
        }
    }
    if len(once) != 0 {
        if err := validateOneOffDependencies(infra, once); err != nil { return plan, err }
    }
    for name := range names {
        if once[name] {
            plan.OneOffInfrastructure = append(plan.OneOffInfrastructure,name)
        } else {
            plan.PersistentInfrastructure = append(plan.PersistentInfrastructure,name)
            if !plan.InfrastructureHooks[name] {
                plan.ExternalInfrastructureImages = append(plan.ExternalInfrastructureImages,name)
            }
        }
    }
    sort.Strings(plan.ExternalInfrastructureImages)
    sort.Strings(plan.OneOffInfrastructure)
    sort.Strings(plan.PersistentInfrastructure)
    return plan,nil
}

// A persistent dependency cannot cause a one-off service to start outside its
// declared stage. Hooks run with --no-deps, after persistent infrastructure
// has started. One-off dependencies on other one-off services are not a
// supported scheduling mechanism; declare separate ordered lifecycle steps.
func validateOneOffDependencies(data []byte, once map[string]bool) error {
    var model struct {
        Include yaml.Node `yaml:"include"`
        Services map[string]map[string]any `yaml:"services"`
    }
    if err := yaml.Unmarshal(data,&model);err!=nil{return err}
    if !model.Include.IsZero() && model.Include.Tag!="!!null" {
        return fmt.Errorf("infrastructure include cannot be used with one-off services")
    }
    graph := map[string][]string{}
    for name, svc := range model.Services {
        if svc["extends"] != nil {
            return fmt.Errorf("infrastructure service %q extends an external declaration; one-off dependencies must be explicit",name)
        }
        add := func(target string) error {
            if _, exists:=model.Services[target]; !exists {
                return fmt.Errorf("infrastructure service %q has unknown dependency %q",name,target)
            }
            if once[target] {
                return fmt.Errorf("infrastructure service %q depends on one-off service %q",name,target)
            }
            graph[name]=append(graph[name],target)
            return nil
        }
        switch deps:=svc["depends_on"].(type) {
        case nil:
        case []any:
            for _, value:=range deps {
                target,ok:=value.(string)
                if !ok {return fmt.Errorf("invalid depends_on in %q",name)}
                if err:=add(target);err!=nil{return err}
            }
        case map[string]any:
            for target:=range deps {if err:=add(target);err!=nil{return err}}
        default:
            return fmt.Errorf("invalid depends_on in %q",name)
        }
        for _, field:=range []string{"links","volumes_from"} {
            if svc[field]==nil {continue}
            values,ok:=svc[field].([]any)
            if !ok {return fmt.Errorf("invalid %s in %q",field,name)}
            for _, raw:=range values {
                value,ok:=raw.(string)
                if !ok {return fmt.Errorf("invalid %s in %q",field,name)}
                target,_,_:=strings.Cut(value,":")
                if err:=add(target);err!=nil{return err}
            }
        }
        for _, field:=range []string{"network_mode","ipc","pid"} {
            if svc[field]==nil {continue}
            value,ok:=svc[field].(string)
            if !ok || strings.Contains(value,"$") {return fmt.Errorf("invalid or dynamic %s in %q",field,name)}
            if strings.HasPrefix(value,"service:") {
                if err:=add(strings.TrimPrefix(value,"service:"));err!=nil{return err}
            }
        }
    }
    visiting, done := map[string]bool{},map[string]bool{}
    var visit func(string) error
    visit=func(name string) error {
        if visiting[name] {return fmt.Errorf("cyclic infrastructure dependencies at %q",name)}
        if done[name] {return nil}
        visiting[name]=true
        for _, target:=range graph[name] {if err:=visit(target);err!=nil{return err}}
        delete(visiting,name)
        done[name]=true
        return nil
    }
    for name:=range model.Services {if err:=visit(name);err!=nil{return err}}
    return nil
}
