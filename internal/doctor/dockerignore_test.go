package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEnvIgnoreCoverage(t *testing.T) {
	cases := map[string]struct {
		content string
		want    envIgnore
	}{
		"nothing":            {"node_modules\n", envIgnore{}},
		"root only":          {".env\n.env.*\n!.env.example\n", envIgnore{root: true}},
		"nested base only":   {"**/.env\n", envIgnore{root: true}},
		"nested variants":    {"**/.env.*\n", envIgnore{root: true}},
		"base and variants":  {"**/.env\n**/.env.*\n!**/.env.example\n", envIgnore{root: true, nested: true}},
		"single glob":        {"**/.env*\n", envIgnore{root: true, nested: true}},
		"crlf and spacing":   {"  **/.env  \r\n**/.env.*\r\n", envIgnore{root: true, nested: true}},
		"example is not env": {"!**/.env.example\n", envIgnore{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".dockerignore")
			if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := readEnvIgnore(path); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := readEnvIgnore(filepath.Join(t.TempDir(), "missing")); got != (envIgnore{}) {
		t.Fatalf("a missing file covers nothing, got %+v", got)
	}
}

func TestDockerignoreExplainsPartialCoverage(t *testing.T) {
	for name, content := range map[string]string{
		"root only":        ".env\n.env.*\n",
		"nested base only": "**/.env\n",
		"nested variants":  "**/.env.*\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, f := range Diagnose(write(t, fixture{".dockerignore": content}), pin) {
				if f.Check != "dockerignore" {
					continue
				}
				if !strings.Contains(f.Message, "only at the root") || !strings.Contains(f.Fix, "**/.env.*") {
					t.Fatalf("message and fix must explain the partial coverage, got %+v", f)
				}
				return
			}
			t.Fatal("want a dockerignore finding")
		})
	}
}
