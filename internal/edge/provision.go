package edge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jmeiracorbal/docker-blue-green/internal/hostscope"
)

// PrepareProject copies the existing host contract without provisioning Edge.
// Only PrepareHost may establish or reconcile the shared infrastructure.
func (m Manager) PrepareProject(path string)error{
    shared,ready,err:=loadProvisioningSettings(filepath.Join(m.Root,".env"))
    if err!=nil{return err}
    if !ready{return errors.New("shared Edge is not configured; configure the server first")}
    values,existing,err:=loadProvisioningSettings(path)
    if err!=nil{return err}
    project:=filepath.Base(filepath.Dir(path))
    if !projectName.MatchString(project){return errors.New("invalid project identifier")}
    projected:=projectSettings(shared,project)
    if existing{
        if !bytes.Equal(encodeEnv(values),encodeEnv(projected)){return errors.New("project environment conflicts with existing Edge settings")}
        return nil
    }
    values=projected
	// Do not overwrite another process's file or any existing application
	// variables. A completed Edge setup can be reused after interruption.
	f, err := os.CreateTemp(filepath.Dir(path), ".project-env-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(encodeEnv(values)); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return fmt.Errorf("create project environment without replacing existing file: %w", err)
	}
	return syncDirectory(filepath.Dir(path))
}

// projectSettings is the host contract as one project sees it: identical,
// except that its ingress network is private to that project.
func projectSettings(host map[string]string,project string) map[string]string {
    values:=make(map[string]string,len(host))
    for key,value:=range host{values[key]=value}
    values["DEPLOY_NETWORK"]=ProjectNetwork(host["DEPLOY_NETWORK"],project)
    return values
}

func loadProvisioningSettings(path string) (map[string]string, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, false, fmt.Errorf("expected a private regular environment file: %s", path)
	}
	values := map[string]string{}
	for _, key := range settingNames {
		values[key] = ""
	}
	if err := readSettings(path, values); err != nil {
		return nil, false, err
	}
	if err := validateSettings(values); err != nil {
		return nil, false, err
	}
	return values, true, nil
}

// PrepareHost is the only administrative writer of shared Edge settings.
// Project environment files are materialized projections, not authorities.
// The network, image and listener bindings remain fixed until explicit migration.
func (m Manager) PrepareHost(ctx context.Context,requested map[string]string)error{
    if m.Runner==nil{return errors.New("Edge runner is required")}
    unlock,err:=m.lock()
    if err!=nil{return err}
    defer unlock()
    path:=filepath.Join(m.Root,".env")
    values,exists,err:=loadProvisioningSettings(path)
    if err!=nil{return err}
    desired,err:=provisioningSettings(values,requested)
    if err!=nil{return err}
    var projections []environmentProjection
    if !exists{
        entries,err:=os.ReadDir(m.Root)
        if err!=nil{return err}
        for _,entry:=range entries{if entry.Name()!="lock"{return errors.New("refusing to adopt an unmanaged Edge installation")}}
    }else{
        projections,err=m.projectProjections(desired)
        if err!=nil{return err}
    }
    // Validate the complete administrative intent before claiming the daemon.
    if _,err:=hostscope.Bind(ctx,filepath.Dir(m.Root),m.Runner);err!=nil{return err}
    if !exists{
        if err:=writeAtomic(path,encodeEnv(desired),0600);err!=nil{return err}
    }else{
        for _,file:=range projections{
            if !bytes.Equal(file.before,file.after){
                if err:=writeAtomic(file.path,file.after,0600);err!=nil{return err}
            }
        }
        if !bytes.Equal(encodeEnv(values),encodeEnv(desired)){
            if err:=writeAtomic(path,encodeEnv(desired),0600);err!=nil{return err}
        }
    }
    // The durable server transaction owns compensation and interruption
    // recovery; retrying this operation converges all projections even if a
    // previous attempt was interrupted between atomic writes.
    return m.ensureLocked(ctx,desired,!exists)
}

type environmentProjection struct{
    path string
    before,after []byte
}
func (m Manager) projectProjections(desired map[string]string)([]environmentProjection,error){
    entries,err:=os.ReadDir(filepath.Dir(m.Root))
    if err!=nil{return nil,err}
    var projections []environmentProjection
    for _,entry:=range entries{
        if entry.Name()==filepath.Base(m.Root){continue}
        if !projectName.MatchString(entry.Name()){continue}
        if !entry.IsDir(){
            if entry.Type()&os.ModeSymlink!=0{return nil,errors.New("unsafe project directory in shared Edge root")}
            continue
        }
        path:=filepath.Join(filepath.Dir(m.Root),entry.Name(),".env")
        values,exists,err:=loadProvisioningSettings(path)
        if err!=nil{return nil,err}
        if !exists{continue}
        expected:=projectSettings(desired,entry.Name())
        for _,key:=range settingNames{
            if key!="CADDY_ACME_EMAIL"&&values[key]!=expected[key]{return nil,fmt.Errorf("project %s has incompatible Edge setting %s",entry.Name(),key)}
        }
        raw,err:=os.ReadFile(path)
        if err!=nil{return nil,err}
        next,err:=projectACMEProjection(raw,desired["CADDY_ACME_EMAIL"])
        if err!=nil{return nil,err}
        projections=append(projections,environmentProjection{path,raw,next})
    }
    return projections,nil
}

func projectACMEProjection(raw []byte,email string)([]byte,error){
    lines:=strings.Split(string(raw),"\n")
    found:=false
    for i,line:=range lines{
        text:=strings.TrimSpace(line)
        if text==""||strings.HasPrefix(text,"#"){continue}
        key,_,ok:=strings.Cut(text,"=")
        if !ok{return nil,errors.New("invalid project environment assignment")}
        key=strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(key),"export "))
        if key!="CADDY_ACME_EMAIL"{continue}
        if found{return nil,errors.New("duplicate project ACME setting")}
        found=true
        lines[i]="CADDY_ACME_EMAIL="+email
    }
    if !found{return nil,errors.New("project Edge projection is missing ACME email")}
    return []byte(strings.Join(lines,"\n")),nil
}

func provisioningSettings(values,requested map[string]string)(map[string]string,error){
	// A new host has no established settings. Defaults are the explicit
	// initial configuration; there is no implicit adoption of other proxies.
	if values == nil {
		values = map[string]string{
			"DEPLOY_NETWORK": "bluegreen",
			"CADDY_IMAGE": "caddy:2.10.2-alpine",
			"CADDY_ACME_EMAIL": "",
			"HTTP_PORT": DefaultHTTPPort,
			"HTTPS_PORT": DefaultHTTPSPort,
		}
		for key, value := range requested {
			if _, ok := values[key]; !ok {
				return nil, fmt.Errorf("unknown Edge setting %s", key)
			}
			values[key] = value
		}
	} else {
        next:=make(map[string]string,len(values))
        for key,value:=range values{next[key]=value}
        for key,value:=range requested{
            if current,ok:=values[key];!ok||(key!="CADDY_ACME_EMAIL"&&current!=value){
                return nil,fmt.Errorf("requested %s conflicts with existing Edge settings; explicit migration required",key)
            }
            next[key]=value
        }
        values=next
    }
	if err := validateSettings(values); err != nil {
		return nil, err
	}
    return values,nil
}
