package openbao

import (
    "encoding/json"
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

func TestEnrollmentStoresOnlyReaderSecretID(t *testing.T){
    state:=projectEnrollmentState{
        Project:"myapi",
        Reader:readerRole{projectRole:projectRole{Name:"reader",RoleID:"reader-role-id"},SecretID:"reader-secret-id"},
        Writer:projectRole{Name:"writer",RoleID:"writer-role-id"},
    }
    raw,err:=json.Marshal(state)
    if err!=nil{t.Fatal(err)}
    var doc map[string]json.RawMessage
    if err:=json.Unmarshal(raw,&doc);err!=nil{t.Fatal(err)}
    if strings.Contains(string(doc["writer"]),"secret_id"){t.Fatal("writer SecretID persisted on host")}
    var restored projectEnrollmentState
    if err:=decodeEnrollment(raw,&restored);err!=nil||restored.Reader.SecretID!=state.Reader.SecretID||restored.Writer!=state.Writer{t.Fatalf("invalid reader/writer enrollment round trip: %v",err)}
    doc["writer"]=json.RawMessage(`{"name":"writer","role_id":"writer-role-id","secret_id":"obsolete"}`)
    obsolete,err:=json.Marshal(doc)
    if err!=nil{t.Fatal(err)}
    if err:=decodeEnrollment(obsolete,&restored);err==nil{t.Fatal("accepted obsolete writer secret state")}
}
