package deploycli

import (
	"errors"
	"flag"
	"io"

	"github.com/jmeiracorbal/docker-blue-green/internal/buildinfo"
	"github.com/jmeiracorbal/docker-blue-green/internal/doctor"
)

var errDoctorFindings = errors.New("the project contract has errors")

// Doctor diagnoses the project contract without changing anything. It exits
// non-zero when a finding is an error so it can gate scripts and agents.
func Doctor(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("dir", ".", "project directory")
	asJSON := flags.Bool("json", false, "machine-readable output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: bluegreen doctor [--dir PATH] [--json]")
	}
	report := doctor.NewReport(doctor.Diagnose(*root, buildinfo.Revision()))
	if err := doctor.Write(out, report, *asJSON); err != nil {
		return err
	}
	if report.Status == "error" {
		return errDoctorFindings
	}
	return nil
}
