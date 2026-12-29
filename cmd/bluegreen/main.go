package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jmeiracorbal/docker-blue-green/internal/buildinfo"
	"github.com/jmeiracorbal/docker-blue-green/internal/server"
	"github.com/jmeiracorbal/docker-blue-green/internal/scaffold"
    "github.com/jmeiracorbal/docker-blue-green/internal/config"
	"github.com/jmeiracorbal/docker-blue-green/internal/deploycli"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "bluegreen:", err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	if len(args)>0 && args[0]=="--internal-server-worker" {
        return server.RunWorker(context.Background(),args[1:],input)
    }
    if len(args) > 0 && args[0] == "server" {
        return server.Run(context.Background(), args[1:], input, output)
    }
	if len(args) > 0 && args[0] == "version" {
		flags := flag.NewFlagSet("version", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		expected := flags.String("require-revision", "", "require the installed source revision to match")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("usage: bluegreen version [--require-revision SHA]")
		}
		requested := false
		flags.Visit(func(f *flag.Flag) { requested = requested || f.Name == "require-revision" })
		if requested {
			revision, err := buildinfo.RequireRevision()
			if err != nil {
				return err
			}
			if !buildinfo.ValidRevision(*expected) || revision != *expected {
				return fmt.Errorf("installed engine revision %s does not match required revision %q", revision, *expected)
			}
		}
		_, err := fmt.Fprintln(output, buildinfo.String())
		return err
	}
    if len(args)>0 && args[0]=="configure" {
        revision, err := buildinfo.RequireRevision()
        if err != nil { return err }
        return deploycli.Configure(args[1:],input,output,revision)
    }
    if len(args)>0 && (args[0]=="bundle" || args[0]=="migrate" || args[0]=="deploy" || args[0]=="rollback" || args[0]=="recover" || args[0]=="secrets" || args[0]=="config" || args[0]=="doctor") {
        return deploycli.Run(args, output)
    }
	if len(args) == 0 || args[0] != "init" {
		return fmt.Errorf("usage: bluegreen init [--dir PATH] [--compose FILE] [--app SERVICE,...] [--infrastructure SERVICE,...] [--ci-runner-labels LABEL1,LABEL2]")
	}
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", ".", "project directory")
	source := flags.String("compose", "", "existing Compose file")
	apps := flags.String("app", "", "comma-separated application services")
	infrastructure := flags.String("infrastructure", "", "comma-separated infrastructure services")
    runnerLabels:=flags.String("ci-runner-labels","","comma-separated GitHub Actions runner labels")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
    if flags.NArg()!=0{return fmt.Errorf("unexpected arguments: %v",flags.Args())}
    var ci *config.CI
    flags.Visit(func(f *flag.Flag){
        if f.Name=="ci-runner-labels"{
            ci=&config.CI{RunnerLabels:split(*runnerLabels)}
        }
    })
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	sourcePath, found, err := scaffold.FindSource(root, *source)
	if err != nil {
		return err
	}
	var doc []byte
	if found {
		command := exec.Command("docker", "compose", "--project-directory", filepath.Dir(sourcePath), "-f", sourcePath, "config", "--format", "json", "--no-interpolate", "--no-env-resolution", "--no-path-resolution", "--no-normalize")
		command.Dir = root
		doc, err = command.CombinedOutput()
		if err != nil {
			return fmt.Errorf("reading Compose configuration: %w: %s", err, strings.TrimSpace(string(doc)))
		}
	}
	revision, err := buildinfo.RequireRevision()
	if err != nil { return err }
	generated, err := scaffold.Generate(scaffold.Options{
		EngineRef: revision,
		Root: root, SourcePath: sourcePath, ComposeJSON: doc,
		AppServices: split(*apps), InfrastructureServices: split(*infrastructure),
		Input: input, Output: output, CI: ci,
	})
	if err != nil {
		return err
	}
	if found {
		for _, file := range generated {
			if file.Path == "deploy/compose.yml" {
				if err := config.ValidateBuildContexts(root, file.Data); err != nil { return err }
			}
			if file.Path == "deploy/infrastructure/compose.yml" {
				if err := config.ValidateInfrastructureBuildContexts(root, file.Data); err != nil { return err }
			}
		}
	}
	if err := scaffold.Write(root, generated); err != nil {
		return err
	}
	for _, file := range generated {
		fmt.Fprintln(output, file.Path)
	}
	return nil
}

func split(value string) []string {
	if value == "" {
		return nil
	}
	items := strings.Split(value, ",")
	for i := range items {
		items[i] = strings.TrimSpace(items[i])
	}
	return items
}
