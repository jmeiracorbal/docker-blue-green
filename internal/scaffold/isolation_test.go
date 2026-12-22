package scaffold

import (
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

type generatedCompose struct {
	Services map[string]struct {
		Networks map[string]any `yaml:"networks"`
	} `yaml:"services"`
	Networks map[string]map[string]any `yaml:"networks"`
}

func generateCompose(t *testing.T, doc string, app, infra []string) (generatedCompose, generatedCompose) {
	t.Helper()
	root := t.TempDir()
	files, err := Generate(Options{
		EngineRef: testEngineRef, Root: root, SourcePath: filepath.Join(root, "compose.yml"),
		ComposeJSON: []byte(doc), AppServices: app, InfrastructureServices: infra,
	})
	if err != nil {
		t.Fatal(err)
	}
	var a, i generatedCompose
	if err := yaml.Unmarshal([]byte(find(files, "deploy/compose.yml")), &a); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(find(files, "deploy/infrastructure/compose.yml")), &i); err != nil {
		t.Fatal(err)
	}
	return a, i
}

// A service name on the shared Edge network resolves to every slot and every
// project attached to it, so only services published in the source may join.
func TestOnlyPublicServicesJoinEdgeNetwork(t *testing.T) {
	app, infra := generateCompose(t, `{"name":"p","services":{
 "web":{"image":"web:1","ports":[{"target":8080,"published":"8080","protocol":"tcp"}]},
 "worker":{"image":"worker:1"},
 "db":{"image":"postgres:16"}}}`, []string{"web", "worker"}, []string{"db"})

	web := app.Services["web"].Networks
	if alias := web["bluegreen"]; alias == nil {
		t.Fatalf("public service must join the Edge network: %v", web)
	}
	if _, ok := web["default"]; !ok {
		t.Errorf("public service lost its slot-private network: %v", web)
	}
	worker := app.Services["worker"].Networks
	if _, ok := worker["bluegreen"]; ok {
		t.Errorf("private service must not join the Edge network: %v", worker)
	}
	for name, networks := range map[string]map[string]any{"web": web, "worker": worker} {
		if _, ok := networks["default"]; !ok {
			t.Errorf("%s needs the slot-private network", name)
		}
		if _, ok := networks[infrastructureNetwork]; !ok {
			t.Errorf("%s must reach the project infrastructure: %v", name, networks)
		}
	}
	shared := app.Networks[infrastructureNetwork]
	if shared["external"] != true || shared["name"] != "${PROJECT_NAME}-infrastructure_default" {
		t.Errorf("infrastructure network must be the project-private one: %v", shared)
	}
	if len(infra.Services["db"].Networks) != 0 {
		t.Errorf("infrastructure must stay off the Edge network: %v", infra.Services["db"].Networks)
	}
}

// Networks declared in the source express the author's own segmentation and
// are kept as they are; only public services gain the Edge network.
func TestExplicitSourceNetworksAreRespected(t *testing.T) {
	app, _ := generateCompose(t, `{"name":"p","services":{
 "web":{"image":"web:1","ports":[{"target":8080,"published":"8080","protocol":"tcp"}],"networks":["front"]},
 "worker":{"image":"worker:1","networks":["back"]},
 "db":{"image":"postgres:16","networks":["back"]}},
 "networks":{"front":{},"back":{"internal":true}}}`, []string{"web", "worker"}, []string{"db"})

	worker := app.Services["worker"].Networks
	if _, ok := worker["bluegreen"]; ok {
		t.Errorf("private service must not join the Edge network: %v", worker)
	}
	if _, ok := worker["default"]; ok {
		t.Errorf("explicit networks must not gain an implicit default: %v", worker)
	}
	if _, ok := worker["back"]; !ok {
		t.Errorf("explicit network was dropped: %v", worker)
	}
	web := app.Services["web"].Networks
	if web["bluegreen"] == nil {
		t.Errorf("public service must join the Edge network: %v", web)
	}
	if _, ok := web["front"]; !ok {
		t.Errorf("explicit network was dropped: %v", web)
	}
}
