package config

import (
    "os"
    "path/filepath"
    "strings"
    "testing"
)

const isolatedCompose = `name: "${PROJECT_NAME}-${DEPLOYMENT_SLOT}"
services:
  app:
    image: "${APP_IMAGE:?}"
    healthcheck:
      test: ["CMD-SHELL", "true"]
    networks:
      edge:
        aliases: ["${PROJECT_NAME}-${DEPLOYMENT_SLOT}-app"]
networks:
  edge:
    external: true
    name: "${DEPLOY_NETWORK}"
`

func TestSlotIsolationRejectsUnmanagedSharedResources(t *testing.T) {
    cases := []struct{name, source, want string}{
        {"valid", isolatedCompose, ""},
        {"static project", strings.Replace(isolatedCompose, "${PROJECT_NAME}-${DEPLOYMENT_SLOT}", "fixed",1), "must use name"},
        {"host port", strings.Replace(isolatedCompose, "    healthcheck:", "    ports: [8080:80]\n    healthcheck:",1), "published ports"},
        {"container name", strings.Replace(isolatedCompose, "    healthcheck:", "    container_name: shared\n    healthcheck:",1), "container_name"},
        {"host network", strings.Replace(isolatedCompose, "    healthcheck:", "    network_mode: host\n    healthcheck:",1), "network_mode"},
        {"unhealthy", strings.Replace(isolatedCompose, "    healthcheck:\n      test: [\"CMD-SHELL\", \"true\"]", "    healthcheck:\n      disable: true",1), "healthcheck"},
        {"missing healthcheck", strings.Replace(isolatedCompose, "    healthcheck:\n      test: [\"CMD-SHELL\", \"true\"]\n", "",1), "healthcheck"},
        {"unpinned image", strings.Replace(isolatedCompose, "${APP_IMAGE:?}", "nginx:latest",1), "image must be supplied"},
        {"privileged", strings.Replace(isolatedCompose, "    healthcheck:", "    privileged: true\n    healthcheck:",1), "privileged"},
        {"writable bind", strings.Replace(isolatedCompose, "    healthcheck:", "    volumes: [./data:/data]\n    healthcheck:",1), "writable host bind"},
        {"readonly bind", strings.Replace(isolatedCompose, "    healthcheck:", "    volumes: [./data:/data:ro]\n    healthcheck:",1), ""},
        {"shared named volume", strings.Replace(isolatedCompose, "    healthcheck:", "    volumes: [shared:/data]\n    healthcheck:",1)+"volumes:\n  shared:\n    external: true\n", "shared named volume"},
        {"private named volume", strings.Replace(isolatedCompose, "    healthcheck:", "    volumes: [private:/data]\n    healthcheck:",1)+"volumes:\n  private: {}\n", ""},
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            root := t.TempDir()
            if err:=os.Mkdir(filepath.Join(root,"deploy"),0700);err!=nil{t.Fatal(err)}
            if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte(tc.source),0600);err!=nil{t.Fatal(err)}
            err:= (Document{Version:CurrentVersion,Project:"demo"}).ValidateSlotIsolation(root)
            if tc.want=="" {
                if err!=nil{t.Fatal(err)}
            } else if err==nil || !strings.Contains(err.Error(),tc.want) {
                t.Fatalf("expected %q, got %v",tc.want,err)
            }
        })
    }
}

func TestImmutableImageSetMustCoverEveryApplicationService(t *testing.T) {
    root:=t.TempDir()
    if err:=os.Mkdir(filepath.Join(root,"deploy"),0700);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte(isolatedCompose),0600);err!=nil{t.Fatal(err)}
    cfg:=Document{Version:CurrentVersion,Project:"demo"}
    if err:=cfg.ValidateReleaseImages(root,map[string]string{"app":"sha256"});err!=nil{t.Fatal(err)}
    if err:=cfg.ValidateReleaseImages(root,map[string]string{"missing":"sha256"});err==nil{t.Fatal("accepted missing app digest")}
    if err:=cfg.ValidateReleaseImages(root,map[string]string{"app":"sha256","extra":"sha256"});err==nil{t.Fatal("accepted extra image")}
}

func TestLegacyImageVariableIsOnlyHistoricalEvidence(t *testing.T){
    root:=t.TempDir()
    if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
    raw:=strings.ReplaceAll(isolatedCompose,"${APP_IMAGE:?}","${APPLICATION_IMAGE:?}")
    if err:=os.WriteFile(filepath.Join(root,"deploy","compose.yml"),[]byte(raw),0644);err!=nil{t.Fatal(err)}
    cfg:=Document{Version:CurrentVersion,Project:"demo"}
    if err:=cfg.ValidateSlotIsolation(root);err==nil{t.Fatal("current admission accepts legacy alias")}
    if err:=cfg.ValidateHistoricalSlotIsolation(root);err!=nil{t.Fatal(err)}
}
