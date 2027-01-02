package config

import (
    "os"
    "path/filepath"
    "strings"
    "testing"
)

func TestLifecycleContractAcceptsStructuredSteps(t *testing.T) {
    raw:=`version: 2
project: demo
lifecycle:
  before_start:
    - service: api
      entrypoint: python
      args: [manage.py, migrate, --noinput]
      timeout_seconds: 180
  before_switch:
    - service: schema-check
      entrypoint: schema-guard
      args: [check, --engine, postgresql, --expected, /schema/expected.json]
      timeout_seconds: 60
`
    cfg,err:=Parse([]byte(raw))
    if err!=nil{t.Fatal(err)}
    if len(cfg.Lifecycle.BeforeStart)!=1 || len(cfg.Lifecycle.BeforeSwitch)!=1 {
        t.Fatalf("lifecycle not parsed: %+v",cfg.Lifecycle)
    }
}

func TestLifecycleRejectsInvalidSteps(t *testing.T) {
    base:=Document{Version:CurrentVersion,Project:"demo",Routes:[]Route{{Host:"demo.example.com",Service:"api",Port:8080}}}
    cases:=[]LifecycleStep{
        {Service:"bad/service",Entrypoint:"python",TimeoutSeconds:30},
        {Service:"api",Entrypoint:"/bin/sh -c",TimeoutSeconds:30},
        {Service:"api",Entrypoint:"python",TimeoutSeconds:0},
        {Service:"api",Entrypoint:"python",TimeoutSeconds:3601},
        {Service:"api",Entrypoint:"python",Args:[]string{"bad\nargument"},TimeoutSeconds:30},
    }
    for _,step:=range cases {
        base.Lifecycle=&Lifecycle{BeforeStart:[]LifecycleStep{step}}
        if err:=base.Validate(true);err==nil{t.Errorf("accepted invalid step: %+v",step)}
    }
    if _,err:=Parse([]byte("version: 2\nproject: demo\nlifecycle:\n  before_start:\n    - service: api\n      entrypoint: python\n      timeout_seconds: 60\n      shell: true\n"));err==nil{
        t.Fatal("accepted unknown lifecycle field")
    }
}

func TestLifecycleValidatesComposeServicesAndReleaseImages(t *testing.T) {
    root:=t.TempDir()
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
    compose:="services:\n  api:\n    image: ${API_IMAGE}\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api\"]\n  worker:\n    image: ${WORKER_IMAGE}\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    cfg:=Document{Version:CurrentVersion,Project:"demo",Routes:[]Route{{Host:"demo.example.com",Service:"api",Port:8080}},
        Lifecycle:&Lifecycle{BeforeSwitch:[]LifecycleStep{{Service:"worker",Entrypoint:"/app/validate",TimeoutSeconds:120}}},
    }
    if err:=cfg.ValidateApplicationServices(root);err!=nil{t.Fatal(err)}
    if err:=cfg.ValidateReleaseImages(root,map[string]string{"api":"pinned-image"});err==nil{
        t.Fatal("accepted hook service absent from release image set")
    }
    if err:=cfg.ValidateReleaseImages(root,map[string]string{"api":"pinned-image","worker":"pinned-worker"});err!=nil{
        t.Fatal(err)
    }
    cfg.Lifecycle.BeforeSwitch[0].Service="missing"
    if err:=cfg.ValidateApplicationServices(root);err==nil{t.Fatal("accepted undefined service")}
}

func TestExplicitInfrastructureExecutionPlan(t *testing.T) {
    app:=[]byte("services:\n  api:\n    image: ${API_IMAGE}\n")
    base:="services:\n  worker:\n    build: ../..\n    image: ${WORKER_IMAGE}\n  task:\n    build: ../..\n    image: ${TASK_IMAGE}\n"
    cfg:=Document{Version:CurrentVersion,Lifecycle:&Lifecycle{
        OneOffServices:[]string{"task"},
        BeforeStart:[]LifecycleStep{{Service:"task",Entrypoint:"/task",TimeoutSeconds:30},{Service:"worker",Entrypoint:"/check",TimeoutSeconds:30}},
    }}
    plan,err:=cfg.executionPlan(app,[]byte(base+"    depends_on: [worker]\n"))
    if err!=nil{t.Fatal(err)}
    if strings.Join(plan.PersistentInfrastructure,",")!="worker"||strings.Join(plan.OneOffInfrastructure,",")!="task"||strings.Join(plan.InfrastructureImages,",")!="task,worker" {
        t.Fatalf("incorrect plan: %+v",plan)
    }
    for _,field:=range []string{"depends_on: [task]","depends_on: {task: {condition: service_completed_successfully}}","links: [task:alias]","volumes_from: [task]","network_mode: service:task","ipc: service:task","pid: service:task"} {
        t.Run(field,func(t *testing.T){
            raw:=strings.Replace(base,"    image: ${WORKER_IMAGE}\n","    image: ${WORKER_IMAGE}\n    "+field+"\n",1)
            if _,err:=cfg.executionPlan(app,[]byte(raw));err==nil||!strings.Contains(err.Error(),"depends on one-off"){t.Fatalf("accepted implicit startup: %v",err)}
        })
    }
    for _,names:=range [][]string{{"task","task"},{"missing"},{"api"}} {
        bad:=cfg
        lifecycle:=*cfg.Lifecycle
        lifecycle.OneOffServices=names
        bad.Lifecycle=&lifecycle
        if _,err:=bad.executionPlan(app,[]byte(base));err==nil{t.Fatalf("accepted invalid one-off declaration: %v",names)}
    }
    bad:=cfg
    lifecycle:=*cfg.Lifecycle
    lifecycle.BeforeStart=[]LifecycleStep{{Service:"worker",Entrypoint:"/check",TimeoutSeconds:30}}
    bad.Lifecycle=&lifecycle
    if _,err:=bad.executionPlan(app,[]byte(base));err==nil{t.Fatal("accepted one-off without a hook")}
    bad=cfg
    bad.Routes=[]Route{{Service:"task",Shared:true}}
    if _,err:=bad.executionPlan(app,[]byte(base));err==nil{t.Fatal("accepted persistent ingress for one-off")}
}

func TestHistoricalLifecycleCannotDeclareNewExecutionModes(t *testing.T) {
    cfg:=Document{Version:historicalVersion,Lifecycle:&Lifecycle{OneOffServices:[]string{"task"}}}
    if err:=cfg.Validate(false);err==nil{t.Fatal("accepted new declaration in historical contract")}
}


func TestExecutionPlanSeparatesExternalInfrastructureImages(t *testing.T) {
    app:=[]byte("services:\n  api:\n    image: ${API_IMAGE}\n")
    infra:=[]byte("services:\n  db:\n    image: postgres:17-alpine\n  cache:\n    image: redis:7-alpine\n  worker:\n    build: ../..\n    image: ${WORKER_IMAGE}\n  task:\n    build: ../..\n    image: ${TASK_IMAGE}\n")
    cfg:=Document{Version:CurrentVersion,Lifecycle:&Lifecycle{
        OneOffServices:[]string{"task"},
        BeforeStart:[]LifecycleStep{{Service:"task",Entrypoint:"/task",TimeoutSeconds:30}},
    }}
    plan,err:=cfg.executionPlan(app,infra)
    if err!=nil{t.Fatal(err)}
    if strings.Join(plan.ApplicationImages,",")!="api"||
        strings.Join(plan.InfrastructureImages,",")!="task,worker"||
        strings.Join(plan.ExternalInfrastructureImages,",")!="cache,db"||
        strings.Join(plan.PersistentInfrastructure,",")!="cache,db,worker"||
        strings.Join(plan.OneOffInfrastructure,",")!="task"{
        t.Fatalf("incorrect image acquisition partition: %+v",plan)
    }
}

func TestExternalOneOffUsesSameExecutionPlan(t *testing.T){
    app:=[]byte("services:\n  api:\n    image: ${API_IMAGE}\n")
    infra:=[]byte("services:\n  task:\n    image: busybox:1.36.1\n")
    cfg:=Document{Version:CurrentVersion,Lifecycle:&Lifecycle{OneOffServices:[]string{"task"},BeforeStart:[]LifecycleStep{{Service:"task",Entrypoint:"true",TimeoutSeconds:30}}}}
    plan,err:=cfg.executionPlan(app,infra)
    if err!=nil{t.Fatal(err)}
    if strings.Join(plan.ExternalInfrastructureImages,",")!="task"||strings.Join(plan.OneOffInfrastructure,",")!="task"||len(plan.PersistentInfrastructure)!=0||len(plan.InfrastructureImages)!=0{t.Fatalf("incorrect external task plan: %+v",plan)}
    if _,err:=cfg.executionPlan(app,[]byte("services:\n  api:\n    image: busybox:1.36.1\n"));err==nil{t.Fatal("accepted conflicting application and external service names")}
}
