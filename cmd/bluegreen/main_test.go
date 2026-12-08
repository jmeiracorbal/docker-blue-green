package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jmeiracorbal/docker-blue-green/internal/buildinfo"
)

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), buildinfo.String()+"\n"; got != want {
		t.Fatalf("version output = %q; want %q", got, want)
	}
}

func TestVersionRejectsUnexpectedArguments(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version", "unexpected"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("version accepted unexpected arguments")
	}
	if out.Len() != 0 {
		t.Fatalf("invalid version invocation produced output: %q", out.String())
	}
}
