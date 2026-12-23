package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclareEnvironmentPreservesAliasesAndRemovesSelectedFile(t *testing.T){
	root:=t.TempDir()
	path:=filepath.Join(root,"deploy","compose.yml")
	if err:=os.MkdirAll(filepath.Dir(path),0755);err!=nil{t.Fatal(err)}
	source:=filepath.Join(root,".env")
	if err:=os.WriteFile(source,[]byte("DB_PASSWORD=never-copy-this\n"),0600);err!=nil{t.Fatal(err)}
	compose:=`services:
  db:
    image: postgres:17
    env_file:
      - ../.env
      - path: ./public.env
        required: true
    environment:
      POSTGRES_PASSWORD: "${DB_PASSWORD}"
      KEEP: existing
`
	if err:=os.WriteFile(path,[]byte(compose),0644);err!=nil{t.Fatal(err)}
	edit,err:=ReadComposeEdit(root)
	if err!=nil{t.Fatal(err)}
	declaration,err:=edit.DeclareEnvironment("db",source,[]string{"DB_PASSWORD"},nil)
	if err!=nil{t.Fatal(err)}
	if len(declaration)!=2{t.Fatalf("expected alias and env-file variable: %v",declaration)}
	if declaration[0].Environment!="DB_PASSWORD"||declaration[1].Environment!="POSTGRES_PASSWORD"||declaration[1].Field!="DB_PASSWORD"{t.Fatal("incorrect alias mapping")}
	prepared,err:=PrepareFileUpdates(root,edit.Updates())
	if err!=nil{t.Fatal(err)}
	defer prepared.Close()
	if err:=prepared.Commit();err!=nil{t.Fatal(err)}
	raw,err:=os.ReadFile(path)
	if err!=nil{t.Fatal(err)}
	if strings.Contains(string(raw),"../.env")||strings.Contains(string(raw),"never-copy-this")||strings.Contains(string(raw),"${DB_PASSWORD}")||!strings.Contains(string(raw),"public.env")||!strings.Contains(string(raw),"KEEP: existing"){t.Fatal("generated Compose normalization was incorrect")}
	edit,err=ReadComposeEdit(root)
	if err!=nil{t.Fatal(err)}
	again,err:=edit.DeclareEnvironment("db",source,[]string{"DB_PASSWORD"},declaration)
	if err!=nil{t.Fatal(err)}
	if string(edit.application)!=string(raw)||len(again)!=2{t.Fatal("declaration is not idempotent")}
}
