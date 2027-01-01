package kontiner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/savana-id/kontiner/sdk"
)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// issue makes a certificate, signed by a, or by itself if a is nil.
func (a *authority) issue(t *testing.T, name string) (authority, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	parent := authority{c, key}
	if a != nil {
		parent = *a
	} else {
		c.IsCA, c.BasicConstraintsValid, c.KeyUsage, c.ExtKeyUsage = true, true, x509.KeyUsageCertSign, nil
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent.cert, key.Public(), parent.key)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return authority{c, key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k})
}

func write(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConnect(t *testing.T) {
	ca, caPEM, _ := (*authority)(nil).issue(t, "ca")
	_, serverCert, serverKey := ca.issue(t, "server")
	pair, err := tls.X509KeyPair(serverCert, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)

	var client, agent string
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, agent = r.TLS.PeerCertificates[0].Subject.CommonName, r.UserAgent()
		w.Header().Set("Connection", "close")
		_, _ = io.WriteString(w, `{"name":"shop"}`)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	s.StartTLS()
	defer s.Close()

	dir := t.TempDir()
	_, cert, key := ca.issue(t, "before")
	write(t, dir, map[string][]byte{"ca.crt": caPEM, "tls.crt": cert, "tls.key": key})
	c, err := Connect(s.URL, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetBox(context.Background(), "shop"); err != nil || client != "before" || agent != "kontiner-cargo" {
		t.Errorf("client %q, agent %q, error %v", client, agent, err)
	}

	if id, err := ID(dir); err != nil || id != fmt.Sprintf("sha256:%x", sha256.Sum256(ca.cert.Raw)) {
		t.Errorf("ID %s, %v", id, err)
	}

	_, cert, key = ca.issue(t, "renewed")
	write(t, dir, map[string][]byte{"tls.crt": cert, "tls.key": key})
	if _, err := c.GetBox(context.Background(), "shop"); err != nil || client != "renewed" {
		t.Errorf("after the renewal: client %q, error %v", client, err)
	}

	// A server that the CA of the cluster did not sign.
	other, otherPEM, _ := (*authority)(nil).issue(t, "other")
	_, cert, key = other.issue(t, "x")
	wrong := t.TempDir()
	write(t, wrong, map[string][]byte{"ca.crt": otherPEM, "tls.crt": cert, "tls.key": key})
	if c, err = Connect(s.URL, wrong); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := c.GetBox(ctx, "shop"); err == nil {
		t.Error("a server with a wrong certificate is accepted")
	}
}

func TestConnectNeedsUsableFiles(t *testing.T) {
	ca, caPEM, _ := (*authority)(nil).issue(t, "ca")
	_, cert, key := ca.issue(t, "a")
	_, _, otherKey := ca.issue(t, "b")
	good := map[string][]byte{"ca.crt": caPEM, "tls.crt": cert, "tls.key": key}
	for name, change := range map[string][]byte{"ca.crt": []byte("x"), "tls.crt": []byte("x"), "tls.key": otherKey} {
		dir := t.TempDir()
		write(t, dir, good)
		write(t, dir, map[string][]byte{name: change})
		if _, err := Connect("https://127.0.0.1:1", dir); err == nil {
			t.Errorf("a wrong %s is accepted", name)
		}
	}
	dir := t.TempDir()
	if _, err := Connect("https://127.0.0.1:1", dir); err == nil {
		t.Error("an empty directory is accepted")
	}
	write(t, dir, good)
	if _, err := Connect("http://127.0.0.1:1", dir); err == nil {
		t.Error("plain HTTP is accepted")
	}
}

// Somebody else can make the tenant at any moment, so to look first is not
// enough, and to replace the quota is never right.
func TestCreateTenantAsksOnce(t *testing.T) {
	status, body := 0, ""
	var got []string
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer s.Close()
	c, err := sdk.New(sdk.Config{Server: s.URL, TLSConfig: s.Client().Transport.(*http.Transport).TLSClientConfig})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		status int
		body   string
		want   error
	}{
		{200, `{"name":"red"}`, nil},
		{409, `{"error":{"code":"conflict","message":"it exists"}}`, ErrTenantExists},
		{405, "Method Not Allowed", sdk.ErrIncompatible}, // a master that is too old
	} {
		status, body, got = x.status, x.body, nil
		if err := New(c, "").CreateTenant(t.Context(), "red", sdk.TenantQuota{}); !errors.Is(err, x.want) {
			t.Errorf("%d: %v", x.status, err)
		}
		if len(got) != 1 || got[0] != "POST /api/v1/tenants/red/quota" {
			t.Errorf("%d: sent %v", x.status, got)
		}
	}
}
