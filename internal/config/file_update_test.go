package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreparedFileUpdatesRejectConcurrentChangeWithoutPublishing(t *testing.T) {
	root:=t.TempDir()
	for _,name:=range []string{"a.yml","b.yml"} {
		if err:=os.WriteFile(filepath.Join(root,name),[]byte("original"),0600);err!=nil{t.Fatal(err)}
	}
	changes:=[]FileUpdate{
		{Path:"a.yml",Original:[]byte("original"),Data:[]byte("new")},
		{Path:"b.yml",Original:[]byte("original"),Data:[]byte("new")},
	}
	prepared,err:=PrepareFileUpdates(root,changes)
	if err!=nil{t.Fatal(err)}
	if err:=os.WriteFile(filepath.Join(root,"b.yml"),[]byte("concurrent"),0600);err!=nil{t.Fatal(err)}
	if err:=prepared.Commit();err==nil{t.Fatal("accepted concurrently modified file")}
	prepared.Close()
	a,err:=os.ReadFile(filepath.Join(root,"a.yml"))
	if err!=nil||string(a)!="original"{t.Fatalf("first file changed: %q, %v",a,err)}
	b,err:=os.ReadFile(filepath.Join(root,"b.yml"))
	if err!=nil||string(b)!="concurrent"{t.Fatalf("concurrent file was overwritten: %q, %v",b,err)}
	staging,err:=filepath.Glob(filepath.Join(root,".bluegreen-update-*"))
	if err!=nil||len(staging)!=0{t.Fatalf("staging leaked: %v, %v",staging,err)}
}

func TestPreparedFileUpdatesRestoreEarlierReplacement(t *testing.T) {
	root := t.TempDir()
	changes := []FileUpdate{
		{Path: "a.yml", Original: []byte("first original"), Data: []byte("first new")},
		{Path: "b.yml", Original: []byte("second original"), Data: []byte("second new")},
	}
	for _, change := range changes {
		if err := os.WriteFile(filepath.Join(root, change.Path), change.Original, 0600); err != nil { t.Fatal(err) }
	}
	prepared, err := PrepareFileUpdates(root, changes)
	if err != nil { t.Fatal(err) }
	defer prepared.Close()
	// Both target files still pass the original-content checks. Only the
	// second replacement fails, after the first rename has succeeded.
	if err := os.Remove(prepared.staged[1].next); err != nil { t.Fatal(err) }
	if err := prepared.Commit(); err == nil { t.Fatal("second replacement unexpectedly succeeded") }
	for _, change := range changes {
		path := filepath.Join(root, change.Path)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(change.Original) {
			t.Fatalf("file %s not restored: %q, %v", change.Path, data, err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 { t.Fatalf("file mode changed for %s: %v", change.Path, err) }
	}
	prepared.Close()
	staging, err := filepath.Glob(filepath.Join(root, ".bluegreen-update-*"))
	if err != nil || len(staging) != 0 { t.Fatalf("staging leaked: %v, %v", staging, err) }
}
