package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jmeiracorbal/docker-blue-green/internal/openbao"
	"gopkg.in/yaml.v3"
)

// DeclareEnvironment preserves explicit service bindings and removes the
// selected developer-side env_file from the proposed Compose document.
func (e *ComposeEdit) DeclareEnvironment(service,source string,names []string,existing []openbao.Reference)([]openbao.Reference,error){
	var result []openbao.Reference
	var document map[string]any
	var definition map[string]any
	var target *[]byte
	var path string
	for _,entry:=range []struct{path string; data *[]byte}{
		{applicationComposePath,&e.application},
		{infrastructureComposePath,&e.infrastructure},
	}{
		if *entry.data==nil{continue}
		var model map[string]any
		if err:=yaml.Unmarshal(*entry.data,&model);err!=nil{return nil,errors.New("invalid generated Compose")}
		services,ok:=model["services"].(map[string]any)
		if !ok{continue}
		rawService,ok:=services[service]
		if !ok{continue}
		if target!=nil{return nil,errors.New("dotenv service is ambiguous across Compose files")}
		var valid bool
		definition,valid=rawService.(map[string]any)
		if !valid{return nil,errors.New("dotenv service must be a mapping")}
		target,document,path=entry.data,model,filepath.Join(e.root,entry.path)
	}
	if target==nil{return nil,fmt.Errorf("unknown Compose service %q",service)}
	pathForCompose:=path
	selected,err:=filepath.Abs(source)
	if err!=nil{return result,err}
	usesFile:=false
	if raw,ok:=definition["env_file"];ok{
		var entries []any
		switch v:=raw.(type){
		case string:entries=[]any{v}
		case []any:entries=v
		default:return result,errors.New("invalid Compose env_file declaration")
		}
		var keep []any
		for _,entry:=range entries{
			var path string
			switch v:=entry.(type){
			case string:path=v
			case map[string]any:path,_=v["path"].(string)
			default:return result,errors.New("invalid Compose env_file entry")
			}
			if path==""{return result,errors.New("invalid Compose env_file path")}
			if !filepath.IsAbs(path){path=filepath.Join(filepath.Dir(pathForCompose),path)}
			absolute,err:=filepath.Abs(path)
			if err!=nil{return result,err}
			if absolute==selected{usesFile=true;continue}
			keep=append(keep,entry)
		}
		if len(keep)==0{delete(definition,"env_file")}else{definition["env_file"]=keep}
	}
	environment:=map[string]any{}
	switch raw:=definition["environment"].(type){
	case nil:
	case map[string]any:
		for key,value:=range raw{environment[key]=value}
	case []any:
		for _,entry:=range raw{
			value,ok:=entry.(string)
			if !ok{return result,errors.New("invalid Compose environment entry")}
			key,val,assigned:=strings.Cut(value,"=")
			if assigned{environment[key]=val}else{environment[key]=nil}
		}
	default:return result,errors.New("invalid Compose environment mapping")
	}
	targetFields:=map[string]string{}
	for _,field:=range names{
		targets:=map[string]bool{}
		for _,ref:=range existing{
			if ref.Service==service&&ref.Field==field&&ref.Path=="env/"+service&&ref.Environment!=""{targets[ref.Environment]=true}
		}
		// Existing explicit references remain authoritative on a repeated
		// configure, even after the original interpolation has been removed.
		if len(targets)==0{
			for key,value:=range environment{
				if key==field||value=="${"+field+"}"||value=="$"+field{targets[key]=true}
			}
			if len(targets)==0||usesFile{targets[field]=true}
		}
		keys:=make([]string,0,len(targets))
		for target:=range targets{keys=append(keys,target)}
		sort.Strings(keys)
		for _,target:=range keys{
			if old,ok:=targetFields[target];ok&&old!=field{return result,errors.New("dotenv fields target the same container variable")}
			targetFields[target]=field
			// An explicit empty declaration avoids host interpolation or
			// leaking local values. The immutable runtime overlay supplies it.
			environment[target]=""
			result=append(result,openbao.Reference{
				Service:service,Name:strings.ToLower(target),Path:"env/"+service,Field:field,Environment:target,
			})
		}
	}
	definition["environment"]=environment
	updated,err:=yaml.Marshal(document)
	if err!=nil{return nil,err}
	*target=updated
	return result,nil
}
