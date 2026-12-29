package deploycli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
)

func bundle(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "pack" {
		return errors.New("usage: bluegreen bundle pack --dir PATH --output FILE")
	}
	flags := flag.NewFlagSet("bundle pack", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("dir", ".", "project directory")
	output := flags.String("output", "", "deployment archive path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *output == "" {
		return errors.New("usage: bluegreen bundle pack --dir PATH --output FILE")
	}
	id, err := deploy.PackBundle(*root, *output)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, id)
	return err
}
