package testfixture

import (
    "encoding/json"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/internal/hostscope"
)

// HostScopeOutput provides the explicitly provisioned daemon scope for
// controller and Edge tests. The scope protocol itself has independent tests.
func HostScopeOutput(dir string,args []string)(string,error,bool){
    switch strings.Join(args," "){
    case "context show":
        return "default",nil,true
    case "context inspect default --format {{.Endpoints.docker.Host}}":
        return "unix:///var/run/docker.sock",nil,true
    case "info --format {{.ID}}":
        return "test-daemon",nil,true
    case "ps -aq --no-trunc --filter label=com.docker.compose.project=bluegreen-edge --filter label=com.docker.compose.service=caddy":
        return "",nil,true
    case "volume inspect --format {{json .Labels}} "+hostscope.VolumeName:
        raw,err:=json.Marshal(map[string]string{
            "io.bluegreen.scope.root":dir,
            "io.bluegreen.scope.daemon":"test-daemon",
            "io.bluegreen.scope.version":"1",
        })
        return string(raw),err,true
    }
    if len(args)>2&&args[0]=="volume"&&args[1]=="create"&&args[len(args)-1]==hostscope.VolumeName{
        return hostscope.VolumeName,nil,true
    }
    return "",nil,false
}
