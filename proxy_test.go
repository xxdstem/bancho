package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTLSFixture(t *testing.T, name string) (TLSCertificateFiles, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	files := TLSCertificateFiles{CertFile: filepath.Join(folder, "server.crt"), KeyFile: filepath.Join(folder, "server.key")}
	if err := os.WriteFile(files.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return files, certificate
}

func TestTLSSelectsWildcardAndSpectatorCertificatesBySNI(t *testing.T) {
	primary, primaryCert := writeTLSFixture(t, "*.ppy.sh")
	spectator, spectatorCert := writeTLSFixture(t, "spectator.osu.ppy.sh")
	config, err := loadServerTLS(primary.CertFile, primary.KeyFile, []TLSCertificateFiles{spectator})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	server.TLS = config
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(primaryCert)
	roots.AddCert(spectatorCert)
	for _, entry := range []struct {
		name string
		cert *x509.Certificate
	}{{"osu.ppy.sh", primaryCert}, {"a.ppy.sh", primaryCert}, {"spectator.osu.ppy.sh", spectatorCert}} {
		t.Run(entry.name, func(t *testing.T) {
			transport := &http.Transport{TLSClientConfig: &tls.Config{ServerName: entry.name, RootCAs: roots, MinVersion: tls.VersionTLS12}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			response, err := client.Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusNoContent || !bytes.Equal(response.TLS.PeerCertificates[0].Raw, entry.cert.Raw) {
				t.Fatal("incorrect TLS certificate selected for " + entry.name)
			}
		})
	}
}

func TestTLSRejectsIncompleteCertificateConfiguration(t *testing.T) {
	primary, _ := writeTLSFixture(t, "*.ppy.sh")
	for _, entry := range []struct {
		name, cert, key string
		additional      []TLSCertificateFiles
	}{
		{name: "missing primary key", cert: primary.CertFile},
		{name: "missing primary certificate", key: primary.KeyFile},
		{name: "additional without primary", additional: []TLSCertificateFiles{primary}},
		{name: "missing additional key", cert: primary.CertFile, key: primary.KeyFile, additional: []TLSCertificateFiles{{CertFile: primary.CertFile}}},
		{name: "invalid certificate file", cert: primary.KeyFile, key: primary.KeyFile},
	} {
		t.Run(entry.name, func(t *testing.T) {
			if _, err := loadServerTLS(entry.cert, entry.key, entry.additional); err == nil {
				t.Fatal("incomplete TLS configuration accepted")
			}
		})
	}
}
