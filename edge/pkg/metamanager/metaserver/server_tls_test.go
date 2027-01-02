/*
Copyright 2027 The KubeEdge Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package metaserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/certificate"
)

type testCert struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCert(t *testing.T, cn string, parent *testCert, usage x509.ExtKeyUsage) *testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	signer, signerKey := tmpl, key
	if parent == nil {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature
	} else {
		signer, signerKey = parent.cert, parent.key
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &testCert{cert: c, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (c *testCert) keyPEM(t *testing.T) []byte {
	der, err := x509.MarshalECPrivateKey(c.key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func (c *testCert) tls(t *testing.T) tls.Certificate {
	pair, err := tls.X509KeyPair(c.pem, c.keyPEM(t))
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

// The MetaServer serves with the saved serving certificate and CA, as startHTTPSServer does.
func TestServeTLSWithSavedCertificates(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCert(t, "ca", nil, 0)
	serving := newTestCert(t, "metaserver", ca, x509.ExtKeyUsageServerAuth)
	if err := os.WriteFile(filepath.Join(dir, "metaserver-current.pem"), append(serving.pem, serving.keyPEM(t)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), ca.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	scm, err := certificate.NewServerCertificateManager(nil, "node", nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	if err := scm.WaitForCAReady(stop); err != nil {
		t.Fatal(err)
	}
	if err := scm.WaitForCertReady(stop); err != nil {
		t.Fatal(err)
	}

	ls := &MetaServer{serverCeriticateManager: scm}
	tlsConfig, err := ls.makeTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		TLSConfig: tlsConfig,
	}
	served := make(chan error, 1)
	go func() { served <- s.ServeTLS(ln, "", "") }()
	defer s.Close()

	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	get := func(certs ...tls.Certificate) error {
		clientConfig := &tls.Config{RootCAs: roots}
		if len(certs) > 0 {
			// Send it even when the server does not list its CA as acceptable.
			clientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &certs[0], nil }
		}
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: clientConfig}}
		resp, err := c.Get("https://" + ln.Addr().String())
		if err == nil {
			resp.Body.Close()
		}
		return err
	}

	if err := get(); err != nil {
		t.Fatalf("request without a client certificate: %v", err)
	}
	if err := get(newTestCert(t, "client", ca, x509.ExtKeyUsageClientAuth).tls(t)); err != nil {
		t.Fatalf("client certificate of the saved CA refused: %v", err)
	}
	other := newTestCert(t, "other", nil, 0)
	if err := get(newTestCert(t, "client", other, x509.ExtKeyUsageClientAuth).tls(t)); err == nil {
		t.Fatal("client certificate of another CA accepted")
	}
	select {
	case err := <-served:
		t.Fatalf("server stopped: %v", err)
	default:
	}
}
