package deploycli

import (
    "bytes"
    "io"
    "encoding/base64"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
    "github.com/jmeiracorbal/docker-blue-green/internal/scaffold"
    "gopkg.in/yaml.v3"
)

const testEngineRef = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func configureTest(args []string, input io.Reader, output io.Writer) error {
    return Configure(args,input,output,testEngineRef)
}

func prepareProject(t *testing.T,root string,service string) {
    t.Helper()
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
    generated,err:=scaffold.Generate(scaffold.Options{EngineRef:testEngineRef})
    if err!=nil{t.Fatal(err)}
    for _,file:=range generated {
        if !strings.HasPrefix(file.Path,".github/workflows/"){continue}
        target:=filepath.Join(root,file.Path)
        if err:=os.MkdirAll(filepath.Dir(target),0755);err!=nil{t.Fatal(err)}
        if err:=os.WriteFile(target,file.Data,0644);err!=nil{t.Fatal(err)}
    }
    if err:=os.WriteFile(filepath.Join(root,"Dockerfile"),[]byte("FROM scratch\n"),0644);err!=nil{t.Fatal(err)}
    compose:="name: \"${PROJECT_NAME}-${DEPLOYMENT_SLOT}\"\nservices:\n  "+service+":\n    build: ..\n    image: \"${"+strings.ToUpper(service)+"_IMAGE}\"\n    healthcheck:\n      test: [\"CMD\", \"true\"]\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-"+service+"\"]\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
}


func saveConfigured(root string,cfg config.Document) error {
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{return err}
    if len(cfg.Routes)>0{return testfixture.SetIngress(root,cfg.Routes)}
    return nil
}

func TestConfigureUniformProjectManifest(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion});err!=nil{t.Fatal(err)}
    args:=[]string{"--dir",root,"--project","myapp","--host","api.example.com","--service","api","--port","8000",
        "--registry-host","ghcr.io","--registry-repository","team/myapp","--registry-username","ci-publisher"}
    var output bytes.Buffer
    if err:=configureTest(args,strings.NewReader(""),&output);err!=nil{t.Fatal(err)}
    if err:=configureTest(args,strings.NewReader(""),&output);err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    if len(cfg.Routes)!=1 || cfg.Project!="myapp" || cfg.Registry==nil || cfg.Registry.Host!="ghcr.io"{
        t.Fatalf("non-idempotent config: %+v",cfg)
    }
    var exported bytes.Buffer
    if err:=Config([]string{"export","--dir",root},&exported);err!=nil{t.Fatal(err)}
    if !strings.Contains(exported.String(),`"api.example.com"`){t.Fatal(exported.String())}
    if err:=configureTest([]string{"--dir",root,"--project","other"},strings.NewReader(""),&bytes.Buffer{});err==nil{
        t.Fatal("accepted changed project identity")
    }
}

func TestConfigureGuided(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"web")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion});err!=nil{t.Fatal(err)}
    answers:=strings.NewReader("myapp\napp.example.com\nweb\n3000\nghcr.io\nteam/myapp\npublisher\nno\n")
    var prompts bytes.Buffer
    if err:=configureTest([]string{"--dir",root},answers,&prompts);err!=nil{t.Fatal(err)}
    if !strings.Contains(prompts.String(),"Public hostname:"){t.Fatalf("missing prompts: %s",prompts.String())}
    cfg,err:=config.Load(root)
    if err!=nil || cfg.Routes[0].Port!=3000 {t.Fatalf("guided config: %+v %v",cfg,err)}
}

func TestIncompleteConfigRejected(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion});err!=nil{t.Fatal(err)}
    if err:=Config([]string{"check","--dir",root},&bytes.Buffer{});err==nil{
        t.Fatal("accepted unfinished configuration")
    }
    if err:=configureTest([]string{"--dir",root,"--project","myapp","--host","invalid..host",
        "--service","api","--port","8000"},strings.NewReader(""),&bytes.Buffer{});err==nil {
        t.Fatal("accepted invalid route")
    }
    cfg,err:=config.Load(root)
    if err!=nil || cfg.Project!=""{t.Fatal("failed configure changed the project")}
}

func TestConfigureRemoteDeploymentAndDisable(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion,Project:"demo",Routes:[]config.Route{
        {Host:"api.example.com",Service:"api",Port:8000}},
        Registry:&config.Registry{Host:"ghcr.io",Repository:"team/demo",Username:"publisher"}});err!=nil{t.Fatal(err)}
    knownHost:="deploy.example.com ssh-ed25519 "+base64.StdEncoding.EncodeToString([]byte("verified-public-host-key-fixture"))
    args:=[]string{"--dir",root,"--deploy-host","deploy.example.com","--deploy-user","deploy",
        "--deploy-port","22","--deploy-known-hosts",knownHost}
    if err:=configureTest(args,strings.NewReader(""),&bytes.Buffer{});err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil || cfg.Deployment==nil || !cfg.Deployment.Enabled {t.Fatalf("remote config not saved: %+v %v",cfg,err)}
    if err:=configureTest([]string{"--dir",root,"--deploy-disabled"},strings.NewReader(""),&bytes.Buffer{});err!=nil{t.Fatal(err)}
    cfg,err=config.Load(root)
    if err!=nil || cfg.Deployment!=nil{t.Fatal("remote deployment not disabled",err)}
}

func TestRejectPartialRegistryAndRemoteFlags(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion,Project:"demo",
        Routes:[]config.Route{{Host:"api.example.com",Service:"api",Port:8000}}});err!=nil{t.Fatal(err)}
    for _,args:=range [][]string{
        {"--dir",root,"--registry-host","ghcr.io"},
        {"--dir",root,"--deploy-host","example.com"},
        {"--dir",root,"--deploy-disabled","--deploy-host","example.com"},
    } {
        if err:=configureTest(args,strings.NewReader(""),&bytes.Buffer{});err==nil {
            t.Fatalf("accepted partial configuration: %v",args)
        }
    }
}

func TestConfigCheckRequiresRegistry(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    cfg:=config.Document{Version:config.CurrentVersion,Project:"demo",Routes:[]config.Route{
        {Host:"api.example.com",Service:"api",Port:8000},
    }}
    if err:=saveConfigured(root,cfg);err!=nil{t.Fatal(err)}
    if err:=Config([]string{"check","--dir",root},&bytes.Buffer{});err==nil{
        t.Fatal("configuration was marked publishable without OCI registry")
    }
    if err:=configureTest([]string{"--dir",root,
        "--registry-host","ghcr.io","--registry-repository","company/demo",
        "--registry-username","ci-publisher"},strings.NewReader(""),&bytes.Buffer{});err!=nil{
        t.Fatal(err)
    }
    if err:=Config([]string{"check","--dir",root},&bytes.Buffer{});err!=nil{t.Fatal(err)}
}

func TestConfigureRunnerLabelsFromProjectContract(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    existing:=config.Document{
        Version:config.CurrentVersion,Project:"demo",
        Routes:[]config.Route{{Host:"api.example.com",Service:"api",Port:8000}},
        Registry:&config.Registry{Host:"ghcr.io",Repository:"team/demo",Username:"publisher"},
    }
    if err:=saveConfigured(root,existing);err!=nil{t.Fatal(err)}
    generated,err:=scaffold.Generate(scaffold.Options{EngineRef:testEngineRef})
    if err!=nil{t.Fatal(err)}
    for _,file:=range generated {
        if file.Path!=".github/workflows/release.yml" && file.Path!=".github/workflows/blue-green.yml" {continue}
        target:=filepath.Join(root,file.Path)
        if err:=os.MkdirAll(filepath.Dir(target),0755);err!=nil{t.Fatal(err)}
        if err:=os.WriteFile(target,file.Data,0644);err!=nil{t.Fatal(err)}
    }
    configure:=func(labels string) error {
        return configureTest([]string{"--dir",root,"--ci-runner-labels",labels},
            strings.NewReader(""),&bytes.Buffer{})
    }
    if err:=configure("self-hosted, linux, x64, build-01");err!=nil{t.Fatal(err)}
    if err:=configure("self-hosted, linux, x64, build-01");err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    if cfg.CI==nil || strings.Join(cfg.CI.RunnerLabels,",")!="self-hosted,linux,x64,build-01" {
        t.Fatalf("runner labels not persisted: %+v",cfg.CI)
    }
    if err:=Config([]string{"check","--dir",root},&bytes.Buffer{});err!=nil{t.Fatal(err)}
    managed,err:=os.ReadFile(filepath.Join(root,".github","workflows","blue-green.yml"))
    if err!=nil{t.Fatal(err)}
    var gate struct {
        Jobs map[string]struct {
            RunsOn []string `yaml:"runs-on"`
            With map[string]string `yaml:"with"`
        } `yaml:"jobs"`
    }
    if err:=yaml.Unmarshal(managed,&gate);err!=nil{t.Fatal(err)}
    labels:=[]string{"self-hosted","linux","x64","build-01"}
    if got:=gate.Jobs["validate"].With["runner_labels_json"];got!=`["self-hosted","linux","x64","build-01"]` {
        t.Fatalf("reusable validator ignores CI configuration: %q",got)
    }
    for _,name:=range []string{"repository-secrets","blue-green"} {
        job:=gate.Jobs[name]
        if strings.Join(job.RunsOn,",")!=strings.Join(labels,",") {
            t.Fatalf("%s has wrong runner labels: %v",name,job.RunsOn)
        }
    }
    release,err:=os.ReadFile(filepath.Join(root,".github","workflows","release.yml"))
    if err!=nil{t.Fatal(err)}
    var publisher struct {
        Jobs map[string]struct {
            With map[string]string `yaml:"with"`
        } `yaml:"jobs"`
    }
    if err:=yaml.Unmarshal(release,&publisher);err!=nil{t.Fatal(err)}
    for _,name:=range []string{"publish","deploy"} {
        if got:=publisher.Jobs[name].With["runner_labels_json"];got!=`["self-hosted","linux","x64","build-01"]` {
            t.Fatalf("%s does not use project runner configuration: %q",name,got)
        }
    }
    var exported bytes.Buffer
    if err:=Config([]string{"export","--dir",root},&exported);err!=nil{t.Fatal(err)}
    if !strings.Contains(exported.String(),`"runner_labels":["self-hosted","linux","x64","build-01"]`) {
        t.Fatalf("missing CI in public export: %s",exported.String())
    }
    for _,invalid:=range []string{"",",","linux,,x64","linux,LINUX","ubuntu latest", "${{ github.token }}"} {
        if err:=configure(invalid);err==nil{t.Errorf("accepted invalid runner labels %q",invalid)}
    }
    cfg,err=config.Load(root)
    if err!=nil || cfg.CI==nil || len(cfg.CI.RunnerLabels)!=4 {
        t.Fatalf("invalid input modified project: %+v, %v",cfg,err)
    }
    if err:=configure("ubuntu-latest");err!=nil{t.Fatal(err)}
    cfg,err=config.Load(root)
    if err!=nil || cfg.CI==nil || strings.Join(cfg.CI.RunnerLabels,",")!="ubuntu-latest" {
        t.Fatalf("runner label replacement failed: %+v, %v",cfg,err)
    }
}

func TestConfigureDeclaresDotenvWithoutValues(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion,OpenBao:&config.OpenBao{Binding:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",Mount:"kv"}});err!=nil{t.Fatal(err)}
    dotenv:=filepath.Join(root,".env")
    if err:=os.WriteFile(dotenv,[]byte("DATABASE_PASSWORD=private-fixture\nJWT_SECRET=\n"),0600);err!=nil{t.Fatal(err)}
    args:=[]string{"--dir",root,"--project","myapp","--host","api.example.com","--service","api","--port","8000",
        "--registry-host","ghcr.io","--registry-repository","team/myapp","--registry-username","ci-publisher",
        "--env-file",dotenv,"--env-service","api"}
    var output bytes.Buffer
    if err:=configureTest(args,strings.NewReader(""),&output);err!=nil{t.Fatal(err)}
    before,err:=os.ReadFile(config.Path(root));if err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil||cfg.OpenBao==nil||cfg.OpenBao.Binding!="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"||len(cfg.OpenBao.Secrets)!=2{
        t.Fatalf("dotenv declaration missing: %v",err)
    }
    if strings.Contains(string(before),"private-fixture")||strings.Contains(output.String(),"private-fixture"){t.Fatal("dotenv value leaked")}
    if err:=configureTest(args,strings.NewReader(""),&output);err!=nil{t.Fatal(err)}
    after,err:=os.ReadFile(config.Path(root));if err!=nil||!bytes.Equal(before,after){t.Fatal("configure is not idempotent")}
}

func TestConfigureRejectsRemovedOpenBaoMountFlag(t *testing.T) {
    if err:=configureTest([]string{"--openbao-mount","other"},strings.NewReader(""),&bytes.Buffer{});err==nil {
        t.Fatal("accepted obsolete mount flag")
    }
}

func TestConfigureRejectsRemovedBackendURL(t *testing.T){
    if err:=configureTest([]string{"--openbao-url","https://bao.example.invalid"},strings.NewReader(""),&bytes.Buffer{});err==nil{t.Fatal("accepted obsolete backend address flag")}
}

func TestConfigCheckRejectsTheSameInvalidBuildAsPublication(t *testing.T) {
	for _,tc:=range []struct{name,replacement,expected string}{
		{"missing-context","build: ../missing","missing"},
		{"missing-definition","build: null","no build definition"},
		{"unsupported-arguments","build: {context: .., args: {SITE_URL: x}}","build.args"},
	}{
		t.Run(tc.name,func(t *testing.T){
			root:=t.TempDir()
			prepareProject(t,root,"api")
			if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion,Project:"demo",Routes:[]config.Route{
				{Host:"api.example.com",Service:"api",Port:8000}},Registry:&config.Registry{Host:"ghcr.io",Repository:"team/demo",Username:"publisher"}});err!=nil{t.Fatal(err)}
			path:=filepath.Join(root,"deploy","compose.yml")
			raw,err:=os.ReadFile(path)
			if err!=nil{t.Fatal(err)}
			if err:=os.WriteFile(path,bytes.Replace(raw,[]byte("build: .."),[]byte(tc.replacement),1),0644);err!=nil{t.Fatal(err)}
			checkErr:=Config([]string{"check","--dir",root},io.Discard)
			matrixErr:=Config([]string{"build-matrix","--dir",root},io.Discard)
			if checkErr==nil||matrixErr==nil||checkErr.Error()!=matrixErr.Error()||!strings.Contains(checkErr.Error(),tc.expected){
				t.Fatalf("check=%v, publication=%v",checkErr,matrixErr)
			}
		})
	}
}

func TestConfigureFailureLeavesEveryProjectFileUntouched(t *testing.T) {
	for _, failure := range []string{"registry","runner","workflow","connection"} {
		t.Run(failure,func(t *testing.T){
			root:=t.TempDir()
			prepareProject(t,root,"api")
			if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion});err!=nil{t.Fatal(err)}
			compose:=filepath.Join(root,"deploy","compose.yml")
			raw,err:=os.ReadFile(compose);if err!=nil{t.Fatal(err)}
			raw=[]byte(strings.Split(string(raw),"    networks:\n")[0])
			if err:=os.WriteFile(compose,raw,0644);err!=nil{t.Fatal(err)}
			args:=[]string{"--dir",root,"--project","demo","--host","api.example.com","--service","api","--port","8000"}
			if failure=="registry" {
				args=append(args,"--registry-host","ghcr.io")
			} else {
				args=append(args,"--registry-host","ghcr.io","--registry-repository","team/demo","--registry-username","ci")
			}
			if failure=="runner"{args=append(args,"--ci-runner-labels","invalid label")}
			if failure=="workflow" {
				if err:=os.WriteFile(filepath.Join(root,".github/workflows/release.yml"),[]byte("jobs: {}\n"),0644);err!=nil{t.Fatal(err)}
			}
			if failure=="connection"{args=append(args,"--connect")}
			paths:=[]string{"deploy/compose.yml","deploy/bluegreen.yml",".github/workflows/release.yml",".github/workflows/blue-green.yml"}
			before:=map[string][]byte{}
			for _,p:=range paths{data,err:=os.ReadFile(filepath.Join(root,p));if err!=nil{t.Fatal(err)};before[p]=data}
			if err:=configureTest(args,strings.NewReader("invalid\n"),io.Discard);err==nil{t.Fatal("accepted invalid configuration")}
			for _,p:=range paths{data,err:=os.ReadFile(filepath.Join(root,p));if err!=nil||!bytes.Equal(before[p],data){t.Fatalf("failed configure changed %s: %v",p,err)}}
		})
	}
}

func TestConfigureCombinesIngressAndEnvironmentEdits(t *testing.T) {
	root:=t.TempDir()
	prepareProject(t,root,"api")
	if err:=saveConfigured(root,config.Document{Version:config.CurrentVersion,OpenBao:&config.OpenBao{Binding:strings.Repeat("a",64),Mount:"kv"}});err!=nil{t.Fatal(err)}
	path:=filepath.Join(root,"deploy","compose.yml")
	raw,err:=os.ReadFile(path);if err!=nil{t.Fatal(err)}
	raw=[]byte(strings.Split(string(raw),"    networks:\n")[0]+"    env_file: ../.env\n")
	if err:=os.WriteFile(path,raw,0644);err!=nil{t.Fatal(err)}
	dotenv:=filepath.Join(root,".env")
	if err:=os.WriteFile(dotenv,[]byte("API_TOKEN=fixture-value\n"),0600);err!=nil{t.Fatal(err)}
	args:=[]string{"--dir",root,"--project","demo","--host","api.example.com","--service","api","--port","8000",
		"--registry-host","ghcr.io","--registry-repository","team/demo","--registry-username","ci","--env-file",dotenv,"--env-service","api"}
	if err:=configureTest(args,strings.NewReader(""),io.Discard);err!=nil{t.Fatal(err)}
	got,err:=os.ReadFile(path);if err!=nil{t.Fatal(err)}
	if !strings.Contains(string(got),"API_TOKEN:")||!strings.Contains(string(got),"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api")||strings.Contains(string(got),"fixture-value")||strings.Contains(string(got),"env_file"){
		t.Fatalf("incomplete or unsafe combined edit:\n%s",got)
	}
	if err:=Config([]string{"check","--dir",root},io.Discard);err!=nil{t.Fatal(err)}
	if err:=configureTest(args,strings.NewReader(""),io.Discard);err!=nil{t.Fatal(err)}
	again,err:=os.ReadFile(path);if err!=nil||!bytes.Equal(got,again){t.Fatalf("combined edit is not idempotent: %v\n%s\n%s",err,got,again)}
}

func TestConfigureUpgradesVersionOnlyAfterCurrentContractValidation(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    cfg:=config.Document{Version:1,Project:"demo",Routes:[]config.Route{
        {Host:"api.example.com",Service:"api",Port:8000}},
        Registry:&config.Registry{Host:"ghcr.io",Repository:"team/demo",Username:"publisher"}}
    if err:=saveConfigured(root,cfg);err!=nil{t.Fatal(err)}
    if err:=Config([]string{"check","--dir",root},io.Discard);err==nil{t.Fatal("old contract passed current validation")}
    if err:=os.MkdirAll(filepath.Join(root,"deploy","infrastructure"),0755);err!=nil{t.Fatal(err)}
    infra:=filepath.Join(root,"deploy","infrastructure","compose.yml")
    body:="services:\n  database:\n    build: ../..\n"
    if err:=os.WriteFile(infra,[]byte(body),0644);err!=nil{t.Fatal(err)}
    before,err:=os.ReadFile(config.Path(root))
    if err!=nil{t.Fatal(err)}
    if err:=configureTest([]string{"--dir",root,"--deploy-disabled"},strings.NewReader(""),io.Discard);err==nil||!strings.Contains(err.Error(),"declares a build"){t.Fatalf("expected invalid infrastructure contract: %v",err)}
    after,err:=os.ReadFile(config.Path(root))
    if err!=nil||!bytes.Equal(before,after){t.Fatal("failed upgrade changed configuration")}
    if err:=os.WriteFile(infra,[]byte(body+"    image: \"${DATABASE_IMAGE}\"\n"),0644);err!=nil{t.Fatal(err)}
    if err:=configureTest([]string{"--dir",root,"--deploy-disabled"},strings.NewReader(""),io.Discard);err!=nil{t.Fatal(err)}
    updated,err:=config.Load(root)
    if err!=nil||updated.Version!=config.CurrentVersion{t.Fatalf("configuration was not upgraded: %+v %v",updated,err)}
    if err:=Config([]string{"check","--dir",root},io.Discard);err!=nil{t.Fatal(err)}
}

func TestConfigureRequiresExplicitHistoricalInfrastructureMode(t *testing.T) {
    root:=t.TempDir()
    prepareProject(t,root,"api")
    cfg:=config.Document{Version:1,Project:"demo",Routes:[]config.Route{
        {Host:"api.example.com",Service:"api",Port:8000}},
        Registry:&config.Registry{Host:"ghcr.io",Repository:"team/demo",Username:"publisher"},
        Lifecycle:&config.Lifecycle{BeforeStart:[]config.LifecycleStep{{Service:"task",Entrypoint:"/task",TimeoutSeconds:30}}},
    }
    if err:=saveConfigured(root,cfg);err!=nil{t.Fatal(err)}
    infra:=filepath.Join(root,"deploy","infrastructure")
    if err:=os.MkdirAll(infra,0755);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(infra,"compose.yml"),[]byte("services:\n  task:\n    build: ../..\n    image: ${TASK_IMAGE}\n"),0644);err!=nil{t.Fatal(err)}
    before,err:=os.ReadFile(config.Path(root))
    if err!=nil{t.Fatal(err)}
    args:=[]string{"--dir",root,"--deploy-disabled"}
    if err:=configureTest(args,strings.NewReader(""),io.Discard);err==nil||!strings.Contains(err.Error(),"review infrastructure service"){t.Fatalf("ambiguous migration: %v",err)}
    after,err:=os.ReadFile(config.Path(root))
    if err!=nil||!bytes.Equal(before,after){t.Fatal("failed upgrade changed configuration")}
    cfg.Version=config.CurrentVersion
    cfg.Lifecycle.OneOffServices=[]string{"task"}
    if err:=saveConfigured(root,cfg);err!=nil{t.Fatal(err)}
    if err:=configureTest(args,strings.NewReader(""),io.Discard);err!=nil{t.Fatal(err)}
    if err:=Config([]string{"check","--dir",root},io.Discard);err!=nil{t.Fatal(err)}
}
