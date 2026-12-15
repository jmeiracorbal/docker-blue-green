package openbao

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// BindingID is a non-secret stable enrollment identifier. It is independent
// of the public URL and does not expose an AppRole credential in a repository.
func BindingID(roleID string)string {
    digest:=sha256.Sum256([]byte(roleID))
    return hex.EncodeToString(digest[:])
}
func ValidateBinding(binding string)error{
    decoded,err:=hex.DecodeString(binding)
    if err!=nil||len(decoded)!=sha256.Size||hex.EncodeToString(decoded)!=binding{return errors.New("invalid OpenBao enrollment binding")}
    return nil
}

// ValidateProjectBinding checks the stable administrator-owned enrollment.
// The deployment follows only its local authenticated proxy.
func ValidateProjectBinding(project,binding string)error{
	if !projectName.MatchString(project){return errors.New("invalid OpenBao project")}
	if err:=ValidateBinding(binding);err!=nil{return err}
	path:=filepath.Join("/etc/bluegreen/openbao",project,"binding")
	f,err:=os.OpenFile(path,os.O_RDONLY|syscall.O_NOFOLLOW,0)
	if err!=nil{return errors.New("OpenBao project has not been enrolled on this server")}
	defer f.Close()
	info,err:=f.Stat()
	if err!=nil||!info.Mode().IsRegular()||info.Mode().Perm()!=0640||info.Size()>4096{return errors.New("unsafe OpenBao enrollment binding")}
	stat,ok:=info.Sys().(*syscall.Stat_t)
	if !ok||stat.Uid!=0{return errors.New("OpenBao enrollment binding is not administrator-owned")}
	raw,err:=io.ReadAll(io.LimitReader(f,4097))
	if err!=nil||len(raw)>4096{return errors.New("cannot read OpenBao enrollment binding")}
	if binding!=string(raw){return errors.New("project OpenBao binding differs from the enrolled backend")}
	return nil
}
