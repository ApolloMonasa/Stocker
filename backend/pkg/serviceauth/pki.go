// Package serviceauth 管理同一 Stocker 实例内的 gRPC 服务身份与调用者身份。
package serviceauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func Directory() string {
	if dir := os.Getenv("STOCKER_PKI_DIR"); dir != "" {
		return dir
	}
	return filepath.Join("data", "pki")
}

var roles = []string{"gateway", "market-data", "strategy"}

// Provision 先在私有临时目录生成完整的一组凭据，再一次性发布。
// 根私钥只在初始化进程内存中存在，运行服务只需自己的子目录。
func Provision(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		for _, role := range roles {
			if _, err := loadTLS(dir, role); err != nil {
				return err
			}
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".pki-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	ca := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "Stocker instance"},
		IsCA:                  true,
		BasicConstraintsValid: true,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign,
	}
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		return err
	}
	for _, role := range roles {
		pub, leaf, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		usage := x509.ExtKeyUsageServerAuth
		if role == "gateway" {
			usage = x509.ExtKeyUsageClientAuth
		}
		cert := &x509.Certificate{Subject: pkix.Name{CommonName: role}, DNSNames: []string{role},
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, pub, key)
		if err != nil {
			return err
		}
		priv, err := x509.MarshalPKCS8PrivateKey(leaf)
		if err != nil {
			return err
		}
		sub := filepath.Join(stage, role)
		if err := os.Mkdir(sub, 0700); err != nil {
			return err
		}
		files := map[string]pem.Block{
			"ca.pem":   {Type: "CERTIFICATE", Bytes: root},
			"cert.pem": {Type: "CERTIFICATE", Bytes: der},
			"key.pem":  {Type: "PRIVATE KEY", Bytes: priv},
		}
		for name, block := range files {
			if err := os.WriteFile(filepath.Join(sub, name), pem.EncodeToMemory(&block), 0600); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(stage, dir); err != nil {
		// 另一个启动命令可能已经发布了整组凭据。
		if _, statErr := os.Stat(dir); statErr == nil {
			return Provision(dir)
		}
		return err
	}
	return nil
}

func loadTLS(dir, role string) (*tls.Config, error) {
	sub := filepath.Join(dir, role)
	cert, err := tls.LoadX509KeyPair(filepath.Join(sub, "cert.pem"), filepath.Join(sub, "key.pem"))
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(sub, "ca.pem"))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("invalid CA for %s", role)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ClientCAs: roots, Certificates: []tls.Certificate{cert}}, nil
}
