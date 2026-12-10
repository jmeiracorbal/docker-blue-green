package server

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"net/url"
	"strings"
	"path/filepath"
	"regexp"

	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
	"github.com/jmeiracorbal/docker-blue-green/internal/edge"
	"github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

func runOpenBao(ctx context.Context,args []string,out io.Writer)error{
	if len(args)==0{return errors.New("usage: bluegreen server openbao bootstrap|unseal|ingress")}
	switch args[0]{
	case "bootstrap":
		flags:=flag.NewFlagSet("server openbao bootstrap",flag.ContinueOnError)
		flags.SetOutput(out)
		project:=flags.String("project","","project identifier")
		account:=flags.String("user","","deployment user")
		external:=flags.String("external-openbao","","existing HTTPS OpenBao origin")
		domain:=flags.String("openbao-domain","","managed OpenBao HTTPS DNS hostname")
		recovery:=flags.String("recovery-file","","administrator-managed recovery bundle")
		token:=flags.String("admin-token-file","","protected OpenBao administration token file")
		writer:=flags.String("writer-file","","protected output file for the developer's project credential")
		if err:=flags.Parse(args[1:]);err!=nil{return err}
		if flags.NArg()!=0||*project==""||*account==""||*writer==""||((*recovery=="")==(*token==""))||((*external=="")==(*domain=="")){
			return errors.New("usage: sudo bluegreen server openbao bootstrap --project NAME --user NAME (--openbao-domain HOST | --external-openbao HTTPS_ORIGIN) (--recovery-file FILE | --admin-token-file FILE) --writer-file FILE")
		}
		if os.Geteuid()!=0{return errors.New("OpenBao bootstrap requires root")}
		if *external!=""&&*recovery!=""{return errors.New("external OpenBao requires an administrator token file")}
		if *writer==*recovery||*writer==*token{return errors.New("writer credential must have a separate destination")}
		network:=""
		if *domain!=""{
			u,err:=user.Lookup(*account)
			if err!=nil{return errors.New("deployment account does not exist")}
			root:=filepath.Join(u.HomeDir,".local","share","docker-blue-green","edge")
			network,err=(edge.Manager{Root:root}).Network()
			if err!=nil{return err}
		}
		cfg,health,err:=openbao.PrepareHost(ctx,*external,*domain,network)
		if err!=nil{return err}
		if cfg.Mode=="managed"{
			if !health.Initialized{
				if *recovery==""{return errors.New("new managed OpenBao requires a protected recovery destination")}
				if err:=openbao.InitializeManaged(ctx,*recovery);err!=nil{return err}
			}else if health.Sealed{
				if *recovery==""{return errors.New("sealed managed OpenBao requires administrator recovery material")}
				if err:=openbao.UnsealManaged(ctx,*recovery);err!=nil{return err}
			}
		}
		if err:=openbao.EnrollProject(ctx,openbao.ProjectEnrollment{Project:*project,DeployUser:*account,RecoveryFile:*recovery,AdminTokenFile:*token,WriterFile:*writer});err!=nil{return err}
		if cfg.Mode=="managed"{
			// The Edge tree belongs to the deploy account. Never write into
			// its home as root, or install a second reverse proxy.
			cmd:=exec.CommandContext(ctx,"/usr/sbin/runuser","-u",*account,"--","/usr/local/bin/bluegreen","server","openbao","ingress","--project",*project)
			cmd.Env=[]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","HOME=/root","LC_ALL=C"}
			cmd.Stdout=out
			cmd.Stderr=out
			if err:=cmd.Run();err!=nil{return fmt.Errorf("publish managed OpenBao ingress: %w",err)}
		}
		_,err=fmt.Fprintf(out,"OpenBao HTTPS origin: %s\nProject writer credential: %s (transfer securely to the developer)\n",cfg.ClientOrigin(),*writer)
		return err
	case "unseal":
		flags:=flag.NewFlagSet("server openbao unseal",flag.ContinueOnError)
		flags.SetOutput(out)
		recovery:=flags.String("recovery-file","","absolute path to protected administrator recovery file")
		if err:=flags.Parse(args[1:]);err!=nil{return err}
		if flags.NArg()!=0||*recovery==""{return errors.New("usage: sudo bluegreen server openbao unseal --recovery-file FILE")}
		if err:=openbao.UnsealManaged(ctx,*recovery);err!=nil{return err}
		_,err:=fmt.Fprintln(out,"Managed OpenBao unsealed.")
		return err
	case "ingress":
		flags:=flag.NewFlagSet("server openbao ingress",flag.ContinueOnError)
		flags.SetOutput(out)
		project:=flags.String("project","","project identifier")
		if err:=flags.Parse(args[1:]);err!=nil{return err}
		if flags.NArg()!=0||!regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`).MatchString(*project){return errors.New("invalid managed OpenBao ingress arguments")}
		home,err:=currentHome()
		if err!=nil{return err}
		dir:=filepath.Join("/etc/bluegreen/openbao",*project)
		ca,err:=os.ReadFile(filepath.Join(dir,"ca.pem"))
		if err!=nil{return err}
		raw,err:=os.ReadFile(filepath.Join(dir,"client_origin"))
		if err!=nil{return err}
		address:=string(raw)
		if err:=openbao.ValidateOrigin(address);err!=nil{return err}
		u,err:=url.Parse(address)
		if err!=nil||u.Port()!=""||strings.TrimRight(address,"/")!="https://"+u.Hostname(){return errors.New("invalid enrolled managed hostname")}
		root:=filepath.Join(home,".local","share","docker-blue-green","edge")
		manager:=edge.Manager{Root:root,Runner:deploy.ExecRunner{}}
		return manager.PublishOpenBao(ctx,u.Hostname(),ca)
	default:
		return errors.New("usage: bluegreen server openbao bootstrap|unseal|ingress")
	}
}
