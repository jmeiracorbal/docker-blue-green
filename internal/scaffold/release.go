package scaffold

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed templates/release.yml
var releaseWorkflowTemplate string

//go:embed templates/blue-green.yml
var validationWorkflowTemplate string

const engineRevisionMarker = "__ENGINE_REVISION__"

func publishWorkflowFile(ref string) File {
	return File{
		Path: ".github/workflows/release.yml",
		Data: []byte(strings.ReplaceAll(releaseWorkflowTemplate, engineRevisionMarker, ref)),
	}
}

func validationWorkflowFile(ref string) File {
	return File{
		Path: ".github/workflows/blue-green.yml",
		Data: []byte(strings.ReplaceAll(validationWorkflowTemplate, engineRevisionMarker, ref)),
	}
}

func validationEnvironmentFile(example []byte) File {
    defaults:=map[string]string{
        "PROJECT_NAME":"bluegreen-ci",
        "DEPLOYMENT_SLOT":"blue",
        "DEPLOY_NETWORK":"bluegreen-ci-edge",
        "CADDY_IMAGE":"caddy:2.10.2-alpine",
        "CADDY_ACME_EMAIL":"ci@example.invalid",
        "HTTP_PORT":"18080",
        "HTTPS_PORT":"18443",
        "APPLICATION_PORT":"8080",
    }
    var out bytes.Buffer
    fmt.Fprintln(&out,"# Non-secret placeholders for validating Compose in CI. Never store credentials here.")
    for _,line:=range strings.Split(strings.TrimSpace(string(example)),"\n"){
        key,_,ok:=strings.Cut(line,"=")
        if !ok || key=="" {continue}
        value,exists:=defaults[key]
        if !exists {
            switch{
            case strings.HasSuffix(key,"_IMAGE"):
                value="ghcr.io/example/bluegreen-ci:validation"
            case strings.HasSuffix(key,"_PORT"):
                value="8080"
            default:
                value="ci-placeholder"
            }
        }
        fmt.Fprintf(&out,"%s=%s\n",key,value)
    }
    return File{Path:".github/blue-green.env",Data:out.Bytes()}
}
