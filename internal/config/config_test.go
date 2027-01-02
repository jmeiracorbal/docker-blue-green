package config

import (
    "encoding/base64"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
    "gopkg.in/yaml.v3"
)

func TestProjectConfigRoundTrip(t *testing.T) {
    root:=t.TempDir()
    cfg:=Document{
        Version:CurrentVersion,
        Project:"myapp",
        Routes:[]Route{{Host:"api.example.com",Service:"api",Port:8000}},
        Registry:&Registry{Host:"ghcr.io",Repository:"team/myapp",Username:"ci-publisher"},
        CI:&CI{RunnerLabels:[]string{"self-hosted","linux","x64","build"}},
        Deployment:&Deployment{Enabled:true,Host:"example.com",User:"deploy",Port:22,
            KnownHosts:"example.com ssh-ed25519 "+base64.StdEncoding.EncodeToString([]byte("verified-host-key-for-ci"))},
        OpenBao:&OpenBao{Binding:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",Mount:"kv",Secrets:[]openbao.Reference{{
            Service:"api",Name:"db_password",Path:"database",Field:"password",
        }}},
    }
    if err:=writeDocumentFixture(root,cfg);err!=nil{t.Fatal(err)}
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte("services:\n  api:\n    image: nginx:1.27-alpine\n"),0644);err!=nil{t.Fatal(err)}
    if err:=writeIngressFixture(root,cfg.Routes);err!=nil{t.Fatal(err)}
    parsed,err:=Load(root)
    if err!=nil{t.Fatal(err)}
    if err:=parsed.Validate(true);err!=nil{t.Fatal(err)}
    if parsed.Project!="myapp" || parsed.Routes[0].Host!="api.example.com" || parsed.CI==nil || len(parsed.CI.RunnerLabels)!=4 || parsed.CI.RunnerLabels[3]!="build" {
        t.Fatalf("incorrect round trip: %+v",parsed)
    }
    manifest,ok:=parsed.Secrets()
    if !ok || manifest.Mount!="kv" || manifest.Secrets[0].Field!="password" {
        t.Fatal("OpenBao references not read from common config")
    }
    data,err:=parsed.Export()
    if err!=nil{t.Fatal(err)}
    if strings.Contains(string(data),"database") || strings.Contains(string(data),"db_password") ||
        !strings.Contains(string(data),"api.example.com") ||
        !strings.Contains(string(data),"ghcr.io") || !strings.Contains(string(data),"example.com") || !strings.Contains(string(data),`"runner_labels":["self-hosted","linux","x64","build"]`) {
        t.Fatalf("public workflow export is unsafe: %s",data)
    }
}

func TestRejectsUnknownAndUnsafeConfiguration(t *testing.T) {
    cases:=[]string{
        "version: 3\nproject: demo\n",
        "version: 2\nproject: ../escape\n",
        "version: 2\nproject: demo\nsecret_value: unsafe\n",
        "version: 2\nproject: demo\nregistry:\n  host: insecure host\n  repository: company/app\n  username: deploy\n",
        "version: 2\nproject: demo\nregistry:\n  host: ghcr.io\n  repository: ../foreign\n  username: deploy\n",
        "version: 2\nproject: demo\nregistry:\n  host: ghcr.io\n  repository: company/app\n  username: deploy\n  token: leaked-credential\n",
        "version: 2\nproject: demo\ndeployment:\n  enabled: true\n  host: example.com\n  user: deploy\n  port: 22\n  known_hosts: attacker.com ssh-ed25519 eHl6eHl6eHl6eHl6eHl6\n",
        "version: 2\nproject: demo\ndeployment:\n  enabled: false\n  host: example.com\n",
        "version: 2\nproject: demo\n---\nversion: 2\n",
        "version: 2\nproject: demo\nroutes:\n - host: api.example.com\n   service: api\n   port: 80\n - host: API.EXAMPLE.COM\n   service: api\n   port: 80\n",
        "version: 2\nproject: demo\nopenbao:\n  binding: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n  mount: kv\n  secrets:\n    - service: api\n      name: db_pass\n      path: ../foreign\n      field: password\n",
        "version: 2\nproject: demo\nopenbao:\n  binding: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n  mount: kv\n  secrets:\n    - service: api\n      name: pw\n      path: db\n      field: password\n      value: do-not-store\n",
    }
    for _,raw:=range cases {
        if _,err:=Parse([]byte(raw));err==nil {t.Errorf("invalid YAML accepted: %s",raw)}
    }
}

func TestInitialRequiresConfiguration(t *testing.T) {
    cfg,err:=Parse(Initial())
    if err!=nil{t.Fatal(err)}
    if err:=cfg.Validate(true);err==nil{t.Fatal("unconfigured project accepted")}
    if _,err:=cfg.Export();err==nil{t.Fatal("exported unconfigured manifest")}
}

func TestPreparedUpdateDoesNotOverwriteSymlink(t *testing.T) {
    root:=t.TempDir()
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0700);err!=nil{t.Fatal(err)}
    victim:=filepath.Join(root,"victim")
    if err:=os.WriteFile(victim,[]byte("leave-me"),0600);err!=nil{t.Fatal(err)}
    if err:=os.Symlink(victim,Path(root));err!=nil{t.Fatal(err)}
    if prepared,err:=PrepareFileUpdates(root,[]FileUpdate{{Path:"deploy/bluegreen.yml",Original:[]byte("leave-me"),Data:[]byte("changed")}});err==nil{prepared.Close();t.Fatal("accepted symlink")}
    b,err:=os.ReadFile(victim)
    if err!=nil || string(b)!="leave-me" {t.Fatalf("victim changed: %q, %v",b,err)}
}

func TestRejectsRoutesOutsideApplicationCompose(t *testing.T) {
    root:=t.TempDir()
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte("services:\n  api:\n    image: nginx:latest\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api\"]\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\n"),0644);err!=nil{
        t.Fatal(err)
    }
    cfg:=Document{Version:CurrentVersion,Project:"demo",Routes:[]Route{{Host:"web.example.com",Service:"web",Port:80}}}
    if err:=cfg.ValidateApplicationServices(root);err==nil{t.Fatal("accepted route to unknown service")}
    cfg.Routes[0].Service="api"
    if err:=cfg.ValidateApplicationServices(root);err!=nil{t.Fatal(err)}
}

func TestRejectLegacySplitConfiguration(t *testing.T) {
    root:=t.TempDir()
    if err:=writeDocumentFixture(root,Document{Version:CurrentVersion,Project:"demo"});err!=nil{t.Fatal(err)}
    legacy:=filepath.Join(root,"deploy","secrets.json")
    if err:=os.WriteFile(legacy,[]byte("{}"),0600);err!=nil{t.Fatal(err)}
    if _,err:=Load(root);err==nil || !strings.Contains(err.Error(),"obsolete"){
        t.Fatalf("silently ignored old secrets.json: %v",err)
    }
}

func TestPublicExportRequiresRegistry(t *testing.T) {
    cfg:=Document{Version:CurrentVersion,Project:"demo",Routes:[]Route{{Host:"demo.example.com",Service:"app",Port:80}}}
    if _,err:=cfg.Export();err==nil{t.Fatal("workflow export accepted absent OCI configuration")}
    cfg.Registry=&Registry{Host:"ghcr.io",Repository:"demo/image",Username:"publisher"}
    exported,err:=cfg.Export()
    if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(exported),`"enabled":false`){t.Fatalf("deployment unexpectedly enabled: %s",exported)}
}

func TestComposeIngressIsTheOnlyRouteAuthority(t *testing.T){
 root:=t.TempDir()
 if err:=writeDocumentFixture(root,Document{Version:CurrentVersion,Project:"demo"});err!=nil{t.Fatal(err)}
 compose:=filepath.Join(root,"deploy","compose.yml")
 if err:=os.WriteFile(compose,[]byte("services:\n  api:\n    image: nginx:1.27-alpine\n"),0644);err!=nil{t.Fatal(err)}
 routes:=[]Route{{Host:"example.com",Service:"api",Port:8000}}
 if err:=writeIngressFixture(root,routes);err!=nil{t.Fatal(err)}
 doc,err:=Load(root)
 if err!=nil||len(doc.Routes)!=1||doc.Routes[0].Host!="example.com"{t.Fatalf("ingress load: %+v %v",doc,err)}
 if err:=writeIngressFixture(root,routes);err!=nil{t.Fatal(err)}
 if err:=writeIngressFixture(root,append(routes,Route{Host:"EXAMPLE.COM",Service:"api",Port:80}));err!=nil{t.Fatal(err)}
 if _,err:=Load(root);err==nil{t.Fatal("duplicate Compose ingress accepted")}
 if err:=os.WriteFile(Path(root),[]byte("version: 2\nproject: demo\nroutes:\n  - host: forbidden.example.com\n    service: api\n    port: 80\n"),0644);err!=nil{t.Fatal(err)}
 if _,err:=Load(root);err==nil{t.Fatal("legacy dual route ownership accepted")}
}

func TestSharedIngressRequiresInfrastructureService(t *testing.T){
 root:=t.TempDir()
 if err:=writeDocumentFixture(root,Document{Version:CurrentVersion,Project:"demo"});err!=nil{t.Fatal(err)}
 compose:=filepath.Join(root,"deploy","compose.yml")
 if err:=os.WriteFile(compose,[]byte("services:\n  api:\n    image: nginx:alpine\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api\"]\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\n"),0644);err!=nil{t.Fatal(err)}
 if err:=writeIngressFixture(root,[]Route{{Host:"api.example.com",Service:"api",Port:80},
     {Host:"storage.example.com",Service:"rustfs",Port:9000,Shared:true}});err!=nil{t.Fatal(err)}
 cfg,err:=Load(root);if err!=nil{t.Fatal(err)}
 if err:=cfg.ValidateApplicationServices(root);err==nil{t.Fatal("shared route accepted missing infrastructure")}
 path:=filepath.Join(root,"deploy","infrastructure","compose.yml")
 if err:=os.MkdirAll(filepath.Dir(path),0755);err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(path,[]byte("services:\n  rustfs:\n    image: rustfs/rustfs:1\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-infrastructure-rustfs\"]\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\n"),0644);err!=nil{t.Fatal(err)}
 if err:=cfg.ValidateApplicationServices(root);err!=nil{t.Fatal(err)}
 if err:=cfg.Validate(true);err!=nil{t.Fatal(err)}
}

func TestCIRunnerLabelsValidation(t *testing.T) {
    for _,labels:=range [][]string{
        {"ubuntu-latest"},
        {"self-hosted","Linux","X64","build-01"},
        {"ubuntu-24.04"},
    } {
        cfg:=Document{Version:CurrentVersion,Project:"demo",CI:&CI{RunnerLabels:labels}}
        if err:=cfg.Validate(false);err!=nil{t.Fatalf("valid labels %q: %v",labels,err)}
    }
    for _,labels:=range [][]string{
        nil,{}, {""}, {"self-hosted",""}, {"ubuntu latest"},
        {"ubuntu-latest","UBUNTU-LATEST"}, {"../path"}, {"weird,comma"},
        {"${{ secrets.TOKEN }}"}, {"label\nvalue"},
    } {
        cfg:=Document{Version:CurrentVersion,Project:"demo",CI:&CI{RunnerLabels:labels}}
        if err:=cfg.Validate(false);err==nil{t.Errorf("accepted unsafe CI labels %q",labels)}
    }
    parsed,err:=Parse([]byte("version: 2\nproject: demo\nci:\n  runner_labels: [self-hosted, linux]\n"))
    if err!=nil{t.Fatal(err)}
    if parsed.CI==nil || len(parsed.CI.RunnerLabels)!=2 {t.Fatalf("CI not parsed: %+v",parsed.CI)}
    for _,bad:=range []string{
        "version: 2\nproject: demo\nci: {}\n",
        "version: 2\nproject: demo\nci:\n  runner_labels: []\n",
        "version: 2\nproject: demo\nci:\n  runner_labels: [linux, LINUX]\n",
        "version: 2\nproject: demo\nci:\n  runner_labels: [linux]\n  owner: other\n",
    } {
        if _,err:=Parse([]byte(bad));err==nil{t.Errorf("accepted unsafe CI mapping %q",bad)}
    }
}

func TestOpenBaoRequiresBindingAndProvisionedMount(t *testing.T) {
    if _,err:=Parse([]byte("version: 2\nproject: demo\nopenbao:\n  address: https://bao.example.com\n  mount: kv\n  secrets: []\n"));err==nil{t.Fatal("accepted obsolete address field")}
    for _, raw:=range []string{
        "version: 2\nproject: demo\nopenbao:\n  mount: kv\n  secrets: []\n",
        "version: 2\nproject: demo\nopenbao:\n  binding: invalid\n  mount: kv\n  secrets: []\n",
        "version: 2\nproject: demo\nopenbao:\n  binding: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n  mount: other\n  secrets: []\n",
    } {
        if _,err:=Parse([]byte(raw));err==nil{t.Fatal("accepted invalid OpenBao contract")}
    }
}

func writeDocumentFixture(root string,cfg Document) error {
    if err:=cfg.Validate(false);err!=nil{return err}
    data,err:=yaml.Marshal(cfg)
    if err!=nil{return err}
    if err:=os.MkdirAll(filepath.Dir(Path(root)),0755);err!=nil{return err}
    return os.WriteFile(Path(root),data,0644)
}

func writeIngressFixture(root string,routes []Route) error {
    edit,err:=ReadComposeEdit(root)
    if err!=nil{return err}
    if err:=edit.SetIngress(routes);err!=nil{return err}
    prepared,err:=PrepareFileUpdates(root,edit.Updates())
    if err!=nil{return err}
    defer prepared.Close()
    return prepared.Commit()
}

func TestProjectEditRejectsChangesToItsOriginalSnapshot(t *testing.T) {
    for _,changed:=range []string{"deploy/bluegreen.yml","deploy/compose.yml","deploy/infrastructure/compose.yml"}{
        t.Run(changed,func(t *testing.T){
            root:=t.TempDir()
            if err:=writeDocumentFixture(root,Document{Version:CurrentVersion,Project:"demo"});err!=nil{t.Fatal(err)}
            application:=filepath.Join(root,"deploy","compose.yml")
            original:=[]byte("services:\n  api:\n    image: nginx:alpine\nx-bluegreen:\n  ingress:\n    - host: original.example.com\n      service: api\n      port: 80\n")
            if err:=os.WriteFile(application,original,0644);err!=nil{t.Fatal(err)}
            edit,err:=ReadProjectEdit(root)
            if err!=nil{t.Fatal(err)}
            if len(edit.Document.Routes)!=1||edit.Document.Routes[0].Host!="original.example.com"{t.Fatal("routes not parsed from snapshot")}
            edit.Document.Routes[0].Host="new.example.com"
            if err:=edit.Compose.SetIngress(edit.Document.Routes);err!=nil{t.Fatal(err)}
            path:=filepath.Join(root,changed)
            if err:=os.MkdirAll(filepath.Dir(path),0755);err!=nil{t.Fatal(err)}
            concurrent:=[]byte("# concurrent edit\n")
            if err:=os.WriteFile(path,concurrent,0644);err!=nil{t.Fatal(err)}
            updates,err:=edit.Updates()
            if err!=nil{t.Fatal(err)}
            if prepared,err:=PrepareFileUpdates(root,updates);err==nil{prepared.Close();t.Fatal("accepted changed snapshot")}
            actual,err:=os.ReadFile(path)
            if err!=nil||string(actual)!=string(concurrent){t.Fatalf("concurrent edit overwritten: %q, %v",actual,err)}
        })
    }
}

// A retained version is readable for verified recovery, but cannot be exported
// or admitted for a new release. Unknown versions never enter either path.
func TestContractVersionAdmission(t *testing.T) {
    for _, version := range []int{historicalVersion, CurrentVersion} {
        cfg := Document{Version:version, Project:"demo"}
        if err:=cfg.Validate(false);err!=nil {t.Fatal(err)}
        err := cfg.RequireCurrentVersion()
        if (err==nil) != (version==CurrentVersion) {t.Fatalf("version %d admission: %v",version,err)}
    }
    for _, version := range []int{0,3,-1} {
        if err:=(Document{Version:version}).Validate(false);err==nil {t.Fatalf("accepted version %d",version)}
    }
}

func TestImageRetentionContract(t *testing.T) {
    for _,tc:=range []struct{body string;want int}{
        {"",0},{"retention: {}\n",0},{"retention:\n  images: 0\n",0},{"retention:\n  images: 2\n",2},
    } {
        parsed,err:=Parse([]byte("version: 2\nproject: demo\n"+tc.body))
        if err!=nil||parsed.ImageRetention()!=tc.want{t.Fatalf("invalid retention %q: %+v %v",tc.body,parsed,err)}
    }
    for _,body:=range []string{"images: -1","images: 1.5","images: 1.0","images: \"2\"","images: true","images: null","images: 99999999999999999999999999999999","unknown: 1","images: 1\n  images: 2"} {
        if _,err:=Parse([]byte("version: 2\nretention:\n  "+body+"\n"));err==nil{t.Fatalf("accepted invalid retention %q",body)}
    }
    if _,err:=Parse([]byte("version: 1\nretention:\n  images: 2\n"));err==nil{t.Fatal("accepted retention in historical contract")}
}

func TestNullRetentionIsNotAnOmittedPolicy(t *testing.T){
    for _,body:=range []string{"retention: null","retention: ~","retention:","retention: !!null null","retention: []","retention: false"}{
        if _,err:=Parse([]byte("version: 2\n"+body+"\n"));err==nil{t.Fatalf("accepted invalid retention declaration %q",body)}
    }
}
