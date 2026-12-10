package openbao

import (
	"strings"
	"testing"
)

func TestProjectPolicySeparation(t *testing.T) {
	reader := rolePolicy("project-a", false)
	writer := rolePolicy("project-a", true)
	if !strings.Contains(reader, `path "kv/data/projects/project-a/*"`) || strings.Contains(reader, `"create"`) {
		t.Fatal("reader policy is not read-only")
	}
	if !strings.Contains(writer, `path "kv/data/projects/project-a/env/*"`) || strings.Contains(writer, `path "kv/data/projects/project-a/*"`) {
		t.Fatal("writer policy is not confined to env")
	}
	if strings.Contains(reader, "projects/project-b") || strings.Contains(writer, "projects/project-b") {
		t.Fatal("cross-project policy")
	}
}

func TestRecoveryBundleValidation(t *testing.T) {
	keys := []string{"fixture-share-00001","fixture-share-00002","fixture-share-00003","fixture-share-00004","fixture-share-00005"}
	if err := validateRecovery(recoveryBundle{Keys:keys,RootToken:"fixture-token"}); err != nil { t.Fatal(err) }
	if err := validateRecovery(recoveryBundle{Keys:keys[:2],RootToken:"fixture-token"}); err == nil { t.Fatal("accepted incomplete recovery") }
	keys[4]=keys[0]
	if err := validateRecovery(recoveryBundle{Keys:keys,RootToken:"fixture-token"}); err == nil { t.Fatal("accepted duplicate recovery shares") }
}
