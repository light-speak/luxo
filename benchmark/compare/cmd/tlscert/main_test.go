package main

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestCertificateLoopbackNames(t *testing.T) {
	dir, err := os.MkdirTemp("../../../../.tmp", "tls-cert-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := generate(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "server.crt"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Issuer.CommonName == "" || cert.Subject.CommonName == "" {
		t.Fatal("JVM clients require a nonempty certificate issuer")
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatal("the explicitly trusted self-signed benchmark certificate must be a signing CA")
	}
	for _, host := range []string{"127.0.0.1", "localhost"} {
		if err := cert.VerifyHostname(host); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	if err := cert.VerifyHostname("unrelated.example"); err == nil {
		t.Fatal("accepted unrelated host")
	}
	if err := generate(dir); err == nil {
		t.Fatal("overwrote existing credentials")
	}
}
