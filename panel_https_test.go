package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nx-panel/addon-kit/addon"
)

func fixtureCertificate(t *testing.T, host string, serial int64) (cert, key []byte, digest string) {
	t.Helper()
	now := time.Now()
	return fixtureCertificateWithValidity(t, host, serial, now.Add(-time.Hour), now.Add(time.Hour))
}

func fixtureCertificateWithValidity(t *testing.T, host string, serial int64, notBefore, notAfter time.Time) (cert, key []byte, digest string) {
	t.Helper()
	return fixtureCertificateWithHosts(t, []string{host}, serial, notBefore, notAfter)
}

func fixtureCertificateWithHosts(t *testing.T, hosts []string, serial int64, notBefore, notAfter time.Time) (cert, key []byte, digest string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     hosts,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}),
		hex.EncodeToString(sum[:])
}

func TestManagedCertificateCommandRequiresBothPublicNames(t *testing.T) {
	const adminHost = "admin.example.org"
	const webHost = "proxy.example.net"
	t.Setenv("NX_OPT_PUBLIC_URL", "https://"+adminHost+":9443")
	t.Setenv("NX_OPT_TELEMT_MODE", "new")
	t.Setenv("NX_OPT_WEB_HOST", webHost)
	now := time.Now()
	for _, tc := range []struct {
		name  string
		hosts []string
		ok    bool
	}{
		{"admin and WEB SANs present", []string{adminHost, webHost}, true},
		{"only admin SAN present", []string{adminHost}, false},
		{"only WEB SAN present", []string{webHost}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cert, _, _ := fixtureCertificateWithHosts(t, tc.hosts, 5, now.Add(-time.Hour), now.Add(time.Hour))
			path := filepath.Join(t.TempDir(), "cert.pem")
			if err := os.WriteFile(path, cert, 0o600); err != nil {
				t.Fatal(err)
			}
			err := run([]string{"check-certificate", path}, io.Discard)
			if (err == nil) != tc.ok {
				t.Fatalf("check-certificate returned %v, want success = %v", err, tc.ok)
			}
		})
	}
}

func TestCheckCertificateCommandChecksDNSAndValidity(t *testing.T) {
	const host = "admin.example.org"
	t.Setenv("NX_OPT_PUBLIC_URL", "https://"+host+":9443")
	correct, _, _ := fixtureCertificate(t, host, 1)
	foreign, _, _ := fixtureCertificate(t, "foreign.example.org", 2)
	now := time.Now()
	expired, _, _ := fixtureCertificateWithValidity(t, host, 3, now.Add(-2*time.Hour), now.Add(-time.Hour))
	future, _, _ := fixtureCertificateWithValidity(t, host, 4, now.Add(time.Hour), now.Add(2*time.Hour))
	for _, tc := range []struct {
		name string
		pem  []byte
		ok   bool
	}{
		{"valid", correct, true},
		{"foreign", foreign, false},
		{"expired", expired, false},
		{"future", future, false},
		{"malformed", []byte("not PEM"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cert.pem")
			if err := os.WriteFile(path, tc.pem, 0o600); err != nil {
				t.Fatal(err)
			}
			err := run([]string{"check-certificate", path}, io.Discard)
			if (err == nil) != tc.ok {
				t.Fatalf("check-certificate returned %v, want success = %v", err, tc.ok)
			}
		})
	}
}

func TestPanelCertificateBootstrapsAndRenewsOverHTTPS(t *testing.T) {
	const host = "admin.example.org"
	cert, key, firstDigest := fixtureCertificate(t, host, 1)
	newCert, newKey, _ := fixtureCertificate(t, host, 2)
	foreign, foreignKey, _ := fixtureCertificate(t, "foreign.example.org", 3)
	var sentForeign atomic.Bool
	var refreshed atomic.Bool
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var certPEM, keyPEM []byte
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/addons/self/certificate/claim":
			var body struct {
				Slug, ClaimCode string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Slug != "telemt-web" || body.ClaimCode != "fixture-claim" {
				http.Error(w, "bad claim", http.StatusForbidden)
				return
			}
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			certPEM, keyPEM = cert, key
		case "GET /api/v1/addons/self/certificate":
			if r.Header.Get("Authorization") != "Bearer fixture-addon-token" {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("If-None-Match") != `"`+firstDigest+`"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if sentForeign.CompareAndSwap(false, true) {
				certPEM, keyPEM = foreign, foreignKey
			} else {
				refreshed.Store(true)
				certPEM, keyPEM = newCert, newKey
			}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"certificate": string(certPEM), "key": string(keyPEM)})
	}))
	defer panel.Close()
	t.Setenv("NX_PANEL_URL", panel.URL)
	t.Setenv("NX_CLAIM_CODE", "fixture-claim")

	rawManifest, err := assets.ReadFile("nx-addon.json")
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	extension, err := addon.New(addon.Config{
		Manifest: rawManifest,
		DataDir:  state,
	}.FromEnv())
	if err != nil {
		t.Fatal(err)
	}

	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reservation.Addr().String()
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	extension.Mount(mux)
	listener := panelHTTPS(host, "", state, extension)
	listener.PanelRefresh = 25 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- listener.Serve(ctx, addr, mux) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("HTTPS listener: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("HTTPS listener did not stop")
		}
	}()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	roots.AppendCertsFromPEM(newCert)
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{ServerName: host, RootCAs: roots},
			DisableKeepAlives: true,
		},
	}
	origin := "https://" + addr
	waitForSerial := func(serial int64) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			res, err := client.Get(origin + "/health")
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK && res.TLS.PeerCertificates[0].SerialNumber.Int64() == serial {
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("HTTPS did not serve test certificate serial %d", serial)
	}
	waitForSerial(1)
	body, err := json.Marshal(map[string]any{
		"claimCode": "fixture-claim",
		"token":     "fixture-addon-token",
		"panel":     map[string]string{"url": panel.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Post(origin+"/nx/setup", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("NX setup status = %d", res.StatusCode)
	}
	waitForSerial(2)
	if !refreshed.Load() {
		t.Fatal("the HTTPS listener did not refresh with token and cached fingerprint")
	}
	saved, err := os.ReadFile(filepath.Join(state, "tls-panel", "cert.pem"))
	if err != nil || !bytes.Equal(saved, newCert) {
		t.Fatalf("updated TLS certificate was not cached: %v", err)
	}
}
