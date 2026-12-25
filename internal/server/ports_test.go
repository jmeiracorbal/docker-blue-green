package server

import (
	"bytes"
	"strings"
	"testing"
)

func portsSpec(t *testing.T) serverState {
	t.Helper()
	applied := serverSpec{User: "deploy", PublicKey: testKey(t), ACMEEmail: "admin@example.invalid", Hostname: "bao.example.invalid", RecoveryFile: "/root/recovery.json"}
	return serverState{Applied: &applied}
}

func TestEdgePortsDefaultToStandardPorts(t *testing.T) {
	spec := serverSpec{}
	if http, https := spec.edgePorts(); http != "80" || https != "443" {
		t.Fatalf("defaults must be 80 and 443, got %s and %s", http, https)
	}
	spec = serverSpec{HTTPPort: "18080", HTTPSPort: "18443"}
	if http, https := spec.edgePorts(); http != "18080" || https != "18443" {
		t.Fatalf("explicit ports must be kept, got %s and %s", http, https)
	}
}

func TestConfigureKeepsPortsUnlessTheyAreRequested(t *testing.T) {
	state := portsSpec(t)
	next, err := desiredServerSpec([]string{"--acme-email", "new@example.invalid"}, strings.NewReader(""), &bytes.Buffer{}, state)
	if err != nil {
		t.Fatal(err)
	}
	if next.HTTPPort != "" || next.HTTPSPort != "" {
		t.Fatalf("a configuration that does not ask for ports must not set them: %+v", next)
	}
}

func TestConfigureAcceptsEqualPortsAndRejectsMigration(t *testing.T) {
	applied := portsSpec(t).Applied
	applied.HTTPPort, applied.HTTPSPort = "18080", "18443"
	state := serverState{Applied: applied}
	if next, err := desiredServerSpec([]string{"--acme-email", "new@example.invalid"}, strings.NewReader(""), &bytes.Buffer{}, state); err != nil || next.HTTPPort != "18080" || next.HTTPSPort != "18443" {
		t.Fatalf("a rerun must keep the configured ports: %+v %v", next, err)
	}
	if _, err := desiredServerSpec([]string{"--http-port", "18080", "--https-port", "18443"}, strings.NewReader(""), &bytes.Buffer{}, state); err != nil {
		t.Fatalf("repeating the same ports must be accepted: %v", err)
	}
	for _, args := range [][]string{{"--http-port", "28080"}, {"--https-port", "28443"}} {
		if _, err := desiredServerSpec(args, strings.NewReader(""), &bytes.Buffer{}, state); err == nil || !strings.Contains(err.Error(), "explicit migration") {
			t.Fatalf("changing %v on a configured host must require migration, got %v", args, err)
		}
	}
	// A host on the default ports cannot be moved implicitly either.
	if _, err := desiredServerSpec([]string{"--http-port", "18080", "--https-port", "18443"}, strings.NewReader(""), &bytes.Buffer{}, portsSpec(t)); err == nil {
		t.Fatal("a host on the default ports accepted a port migration")
	}
}

func TestServerSpecValidatesPorts(t *testing.T) {
	base := *portsSpec(t).Applied
	if err := validateServerSpec(base); err != nil {
		t.Fatalf("the base specification must be valid: %v", err)
	}
	for name, ports := range map[string][2]string{
		"not a number":             {"web", ""},
		"out of range":             {"", "70000"},
		"equal":                    {"8443", "8443"},
		"clashes with the default": {"443", ""},
	} {
		t.Run(name, func(t *testing.T) {
			spec := base
			spec.HTTPPort, spec.HTTPSPort = ports[0], ports[1]
			if err := validateServerSpec(spec); err == nil {
				t.Fatalf("accepted ports %v", ports)
			}
		})
	}
	spec := base
	spec.HTTPPort, spec.HTTPSPort = "18080", "18443"
	if err := validateServerSpec(spec); err != nil {
		t.Fatalf("rejected valid ports: %v", err)
	}
}

func TestEdgeWorkerRequiresEveryArgument(t *testing.T) {
	for _, args := range [][]string{{"edge"}, {"edge", "a@example.invalid"}, {"edge", "a@example.invalid", "18080"}} {
		if err := RunWorker(nil, args, strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("worker accepted %v: %v", args, err)
		}
	}
}

func TestOriginCarriesTheHTTPSPortOnlyWhenNotStandard(t *testing.T) {
	spec := serverSpec{Hostname: "bao.example.invalid"}
	if got := spec.origin(); got != "https://bao.example.invalid" {
		t.Fatalf("default port must not appear in the origin, got %s", got)
	}
	spec.HTTPSPort = "443"
	if got := spec.origin(); got != "https://bao.example.invalid" {
		t.Fatalf("explicit 443 must not appear in the origin, got %s", got)
	}
	spec.HTTPSPort = "18443"
	if got := spec.origin(); got != "https://bao.example.invalid:18443" {
		t.Fatalf("custom port must be part of the origin, got %s", got)
	}
	external := serverSpec{External: "https://bao.example.com", HTTPSPort: "18443"}
	if got := external.origin(); got != "https://bao.example.com" {
		t.Fatalf("an external origin is used as given, got %s", got)
	}
}
