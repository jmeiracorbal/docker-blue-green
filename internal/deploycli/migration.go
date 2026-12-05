package deploycli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
)

func migrate(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "digest" {
		flags := flag.NewFlagSet("migrate digest", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		dir := flags.String("dir", "", "independently authenticated historical release directory")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *dir == "" {
			return errors.New("usage: bluegreen migrate digest --dir HISTORICAL_ARCHIVE")
		}
		id, err := deploy.BundleDigest(*dir)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id)
		return err
	}
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("dir", ".", "existing deployment directory")
	project := flags.String("project", "", "project identifier")
	envFile := flags.String("env-file", "", "existing local Compose environment file")
	active := deploy.HistoricalBundle{}
	previous := deploy.HistoricalBundle{}
	flags.StringVar(&active.Root, "active-dir", "", "historical active release directory")
	flags.StringVar(&active.Version, "active-version", "", "persisted active release version")
	flags.StringVar(&active.SHA256, "active-sha256", "", "expected active bundle SHA-256")
	flags.StringVar(&previous.Root, "previous-dir", "", "historical previous release directory")
	flags.StringVar(&previous.Version, "previous-version", "", "persisted previous release version")
	flags.StringVar(&previous.SHA256, "previous-sha256", "", "expected previous bundle SHA-256")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *project == "" || active.Root == "" || active.Version == "" || active.SHA256 == "" {
		return errors.New("usage: bluegreen migrate --project NAME --active-dir PATH --active-version VERSION --active-sha256 SHA256 [--previous-dir PATH --previous-version VERSION --previous-sha256 SHA256] [--dir PATH] [--env-file FILE]")
	}
	if previous != (deploy.HistoricalBundle{}) && (previous.Root == "" || previous.Version == "" || previous.SHA256 == "") {
		return errors.New("previous release requires all three historical evidence flags")
	}
	c, err := newController(*root, *envFile, 0)
	if err != nil {
		return err
	}
	if err := c.Migrate(context.Background(), deploy.Migration{Project: *project, Active: active, Previous: previous}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Verified immutable historical bundles for %s\n", *project)
	return err
}
