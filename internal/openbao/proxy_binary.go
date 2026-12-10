package openbao

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Use the same versioned OpenBao distribution as the managed service; never
// overwrite an unrelated system installation or use a PATH-selected binary.
func installProxyExecutable(ctx context.Context)(string,error) {
	const image="ghcr.io/openbao/openbao:2.7.1"
	const destination="/usr/local/bin/bluegreen-bao"
	if _,err:=dockerHost(ctx,"pull",image);err!=nil{return "",err}
	raw,err:=dockerHost(ctx,"image","inspect","--format","{{.Id}}",image)
	if err!=nil{return "",err}
	imageID:=strings.TrimSpace(string(raw))
	if !strings.HasPrefix(imageID,"sha256:")||len(imageID)!=71{return "",errors.New("invalid OpenBao image identity")}
	dir,err:=os.MkdirTemp("","bluegreen-bao-")
	if err!=nil{return "",err}
	defer os.RemoveAll(dir)
	path:=filepath.Join(dir,"bao")
	f,err:=os.OpenFile(path,os.O_CREATE|os.O_EXCL|os.O_WRONLY,0700)
	if err!=nil{return "",err}
	cmd:=exec.CommandContext(ctx,"/usr/bin/docker","--host","unix:///var/run/docker.sock","run","--rm","--network","none","--read-only","--cap-drop","ALL","--security-opt","no-new-privileges","--entrypoint","/bin/cat",imageID,"/usr/bin/bao")
	cmd.Env=[]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","HOME=/root","LC_ALL=C"}
	cmd.Stdout=f
	err=cmd.Run()
	closeErr:=f.Close()
	if err!=nil||closeErr!=nil{return "",errors.New("cannot extract the OpenBao proxy executable")}
	info,err:=os.Stat(path)
	if err!=nil{return "",err}
	if info.Size()<1<<20||info.Size()>256<<20{return "",errors.New("invalid OpenBao executable size")}
	version,err:=exec.CommandContext(ctx,path,"version").Output()
	if err!=nil||!strings.Contains(string(version),"v2.7.1"){return "",errors.New("OpenBao executable version differs from the managed distribution")}
	data,err:=os.ReadFile(path)
	if err!=nil{return "",err}
	if err:=writeHostFile(destination,data,0755,0,0);err!=nil{return "",fmt.Errorf("install OpenBao proxy: %w",err)}
	return destination,nil
}
