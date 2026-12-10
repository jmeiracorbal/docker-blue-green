package openbao

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The managed instance is reachable only over loopback. Its dedicated CA is
// used solely for this endpoint. Keep the CA certificate but never persist
// its signing key; certificate replacement is an explicit operation.
func ensureHostTLS(root string) ([]byte, error) {
	dir := filepath.Join(root, "tls")
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(root, ".tls-")
		if err != nil { return nil, err }
		defer os.RemoveAll(stage)
		ca, cert, key, err := newHostTLS()
		if err != nil { return nil, err }
		for _, f := range []struct {
			name string
			data []byte
			mode os.FileMode
			uid int
		}{
			{"ca.pem", ca, 0444, 0},
			{"server.pem", cert, 0444, 0},
			{"server-key.pem", key, 0400, serverUID},
		} {
			if err := writeHostFile(filepath.Join(stage, f.name), f.data, f.mode, f.uid, f.uid); err != nil { return nil, err }
		}
		if err := os.Chown(stage, serverUID, serverUID); err != nil { return nil, err }
		if err := os.Rename(stage, dir); err != nil { return nil, err }
		if err := syncHostDir(root); err != nil { return nil, err }
	} else if err != nil { return nil, err }
	info, err := os.Lstat(dir)
	if err != nil { return nil, err }
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != serverUID {
		return nil, errors.New("unsafe managed OpenBao TLS directory")
	}
	read := func(name string, mode os.FileMode, uid int) ([]byte,error) {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil { return nil, err }
		if !info.Mode().IsRegular() || info.Mode().Perm() != mode || int(info.Sys().(*syscall.Stat_t).Uid) != uid {
			return nil, errors.New("unsafe managed OpenBao TLS file")
		}
		return os.ReadFile(path)
	}
	ca, err := read("ca.pem",0444,0)
	if err != nil { return nil,err }
	cert, err := read("server.pem",0444,0)
	if err != nil { return nil,err }
	key, err := read("server-key.pem",0400,serverUID)
	if err != nil { return nil,err }
	pair, err := tls.X509KeyPair(cert,key)
	if err != nil { return nil,errors.New("invalid managed OpenBao TLS key pair") }
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil { return nil,err }
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) { return nil, errors.New("invalid managed OpenBao CA") }
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName:"127.0.0.1"}); err != nil {
		return nil, errors.New("managed OpenBao TLS certificate invalid or expired; explicit renewal required")
	}
	return ca,nil
}

func newHostTLS() (ca, cert, key []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(),rand.Reader)
	if err != nil { return nil,nil,nil,err }
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(),rand.Reader)
	if err != nil { return nil,nil,nil,err }
	serial := func() (*big.Int,error) {
		return rand.Int(rand.Reader,new(big.Int).Lsh(big.NewInt(1),128))
	}
	caSerial, err := serial()
	if err != nil { return nil,nil,nil,err }
	serverSerial, err := serial()
	if err != nil { return nil,nil,nil,err }
	now := time.Now()
	issuer := &x509.Certificate{
		SerialNumber:caSerial, Subject:pkix.Name{CommonName:"Blue-Green OpenBao host CA"},
		NotBefore:now.Add(-time.Minute), NotAfter:now.AddDate(5,0,0),
		IsCA:true, BasicConstraintsValid:true, MaxPathLenZero:true,
		KeyUsage:x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	leaf := &x509.Certificate{
		SerialNumber:serverSerial, Subject:pkix.Name{CommonName:"Blue-Green OpenBao"},
		NotBefore:issuer.NotBefore, NotAfter:issuer.NotAfter,
		IPAddresses:[]net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:x509.KeyUsageDigitalSignature, ExtKeyUsage:[]x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	caDER, err := x509.CreateCertificate(rand.Reader,issuer,issuer,&caKey.PublicKey,caKey)
	if err != nil { return nil,nil,nil,err }
	leafDER, err := x509.CreateCertificate(rand.Reader,leaf,issuer,&serverKey.PublicKey,caKey)
	if err != nil { return nil,nil,nil,err }
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil { return nil,nil,nil,err }
	return pem.EncodeToMemory(&pem.Block{Type:"CERTIFICATE",Bytes:caDER}),
		pem.EncodeToMemory(&pem.Block{Type:"CERTIFICATE",Bytes:leafDER}),
		pem.EncodeToMemory(&pem.Block{Type:"PRIVATE KEY",Bytes:keyDER}),nil
}
