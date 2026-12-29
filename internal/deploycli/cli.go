package deploycli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
)

func Run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: bluegreen deploy --release FILE | bluegreen rollback --project NAME")
	}
	switch args[0] {
    case "config":
        return Config(args[1:],out)
	case "bundle":
		return bundle(args[1:], out)
	case "doctor":
		return Doctor(args[1:], out)
	case "secrets":
		return checkSecrets(args[1:], out)
	case "migrate":
        return migrate(args[1:], out)
	case "deploy":
		flags := flag.NewFlagSet("deploy", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		root := flags.String("dir", ".", "deployment directory")
		release := flags.String("release", "", "release manifest (JSON)")
		envFile := flags.String("env-file", "", "local Compose environment file")
		archive := flags.String("bundle-archive", "", "received immutable deployment archive")
		digest := flags.String("bundle-digest", "", "expected SHA-256 of the deployment tree")
		wait := flags.Int("wait-seconds", 120, "healthcheck timeout")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *release == "" || *wait < 1 || (*archive == "") != (*digest == "") || (*archive != "" && *envFile == "") {
			return errors.New("usage: bluegreen deploy --release FILE [--dir PATH] [--env-file FILE] [--wait-seconds N] [--bundle-archive FILE --bundle-digest SHA256]")
		}
		r, err := deploy.ParseRelease(*release)
		if err != nil {
			return err
		}
		c, err := newController(*root, *envFile, time.Duration(*wait)*time.Second)
		if err != nil {
			if *archive != "" { return deploy.RemoteEnvironmentFailure() }
			return err
		}
		if *archive != "" {
			err = c.DeployArchive(context.Background(), r, *archive, *digest)
		} else {
			err = c.Deploy(context.Background(), r)
		}
		if err != nil { return err }
		fmt.Fprintf(out, "Release %s is active for %s\n", r.Version, r.Project)
		return nil
	case "rollback", "recover":
        operation := args[0]
		flags := flag.NewFlagSet(operation, flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		root := flags.String("dir", ".", "deployment directory")
		project := flags.String("project", "", "project identifier")
		envFile := flags.String("env-file", "", "local Compose environment file")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *project == "" {
			return fmt.Errorf("usage: bluegreen %s --project NAME [--dir PATH] [--env-file FILE]", operation)
		}
		c, err := newController(*root, *envFile, 0)
		if err != nil {
			return err
		}
		if operation == "recover" {
            if err := c.Recover(context.Background(), *project); err != nil { return err }
            fmt.Fprintf(out, "No incomplete transaction for %s\n", *project)
            return nil
        }
        if err := c.Rollback(context.Background(), *project); err != nil {
			return err
		}
		fmt.Fprintf(out, "Previous release restored for %s\n", *project)
		return nil
	default:
		return fmt.Errorf("unsupported command %q", args[0])
	}
}

func newController(root, envFile string, wait time.Duration) (deploy.Controller, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return deploy.Controller{}, err
	}
	if envFile != "" {
		if !filepath.IsAbs(envFile) {
			envFile = filepath.Join(abs, envFile)
		}
		info, err := os.Stat(envFile)
		if err != nil {
			return deploy.Controller{}, err
		}
		if info.IsDir() {
			return deploy.Controller{}, fmt.Errorf("env-file is a directory: %s", envFile)
		}
	}
	if strings.TrimSpace(abs) == "" {
		return deploy.Controller{}, errors.New("invalid working directory")
	}
	return deploy.Controller{Root: abs, EnvFile: envFile, WaitTimeout: wait}, nil
}
