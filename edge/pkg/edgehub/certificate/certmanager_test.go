/*
Copyright 2022 The KubeEdge Authors.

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

package certificate

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/kubeedge/common/constants"
	commhttp "github.com/kubeedge/kubeedge/edge/pkg/edgehub/certificate/http"
	httpfake "github.com/kubeedge/kubeedge/edge/pkg/edgehub/certificate/http/fake"
	"github.com/kubeedge/kubeedge/pkg/security/certs"
)

func TestGetCurrent(t *testing.T) {
	err := genFakeCerts()
	require.NoError(t, err)

	defer func() {
		if err := os.RemoveAll(fakeCertsDir); err != nil {
			t.Error(err)
		}
	}()

	t.Run("invalid node name", func(t *testing.T) {
		cm := &CertManager{
			NodeName: "node1",
			caFile:   filepath.Join(fakeCertsDir, "ca.crt"),
			certFile: filepath.Join(fakeCertsDir, "server.crt"),
			keyFile:  filepath.Join(fakeCertsDir, "server.key"),
		}
		_, err := cm.getCurrent()
		require.ErrorContains(t, err, "certificate CN system:node:testnode does not match node name node1")
	})

	t.Run("get tls certificate successfully", func(t *testing.T) {
		cm := &CertManager{
			NodeName: "testnode",
			caFile:   filepath.Join(fakeCertsDir, "ca.crt"),
			certFile: filepath.Join(fakeCertsDir, "server.crt"),
			keyFile:  filepath.Join(fakeCertsDir, "server.key"),
		}
		tlscert, err := cm.getCurrent()
		require.NoError(t, err)
		require.NotNil(t, tlscert)
	})
}

func TestGetCACert(t *testing.T) {
	const fakehost = "http://localhost"

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	patches.ApplyFunc(commhttp.SendRequest,
		func(_ *http.Request, _ *http.Client) (*http.Response, error) {
			return &http.Response{Body: httpfake.NewFakeBodyReader([]byte{})}, nil
		})

	_, err := GetCACert(fakehost + "/ca.crt")
	require.NoError(t, err)
}

func TestGetEdgeCert(t *testing.T) {
	const (
		fakehost = "http://localhost"
	)

	t.Run("request failed", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyFunc(commhttp.NewHTTPClientWithCA,
			func(capem []byte, certificate tls.Certificate) (*http.Client, error) {
				return &http.Client{}, nil
			})
		patches.ApplyFunc(commhttp.SendRequest,
			func(_ *http.Request, _ *http.Client) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       httpfake.NewFakeBodyReader([]byte("test error")),
				}, nil
			})

		cm := &CertManager{}
		_, _, err := cm.GetEdgeCert(fakehost+constants.DefaultCAURL, []byte{}, tls.Certificate{}, "")
		require.Error(t, err)
		require.ErrorContains(t, err, "failed to call http, code: 500, message: test error")
	})

	t.Run("request successful", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyFunc(commhttp.NewHTTPClientWithCA,
			func(capem []byte, certificate tls.Certificate) (*http.Client, error) {
				return &http.Client{}, nil
			})
		patches.ApplyFunc(commhttp.SendRequest,
			func(_ *http.Request, _ *http.Client) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       httpfake.NewFakeBodyReader([]byte("test cert...")),
				}, nil
			})

		cm := &CertManager{}
		_, _, err := cm.GetEdgeCert(fakehost+constants.DefaultCAURL, []byte{}, tls.Certificate{}, "")
		require.NoError(t, err)
	})
}

const (
	fakeCertsDir = "fake-certs"
)

func genFakeCerts() error {
	cahandler := certs.GetCAHandler(certs.CAHandlerTypeX509)
	pk, err := cahandler.GenPrivateKey()
	if err != nil {
		return fmt.Errorf("failed to generate a private key, err: %v", err)
	}
	caPem, err := cahandler.NewSelfSigned(pk)
	if err != nil {
		return fmt.Errorf("failed to create Certificate Authority, error: %v", err)
	}

	certshandler := certs.GetHandler(certs.HandlerTypeX509)
	csrPem, err := certshandler.CreateCSR(pkix.Name{
		Country:      []string{"CN"},
		Organization: []string{"system:nodes"},
		Locality:     []string{"Hangzhou"},
		Province:     []string{"Zhejiang"},
		CommonName:   "system:node:testnode",
	}, pk, nil)
	if err != nil {
		return fmt.Errorf("failed to create a csr of edge cert, err %v", err)
	}
	certBlock, err := certshandler.SignCerts(certs.SignCertsOptionsWithCSR(
		csrPem.Bytes,
		caPem.Bytes,
		pk.DER(),
		[]x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		time.Hour,
	))
	if err != nil {
		return fmt.Errorf("fail to sign certs, err: %v", err)
	}
	fileContents := map[string][]byte{
		filepath.Join(fakeCertsDir, "ca.crt"):     pem.EncodeToMemory(caPem),
		filepath.Join(fakeCertsDir, "server.crt"): pem.EncodeToMemory(certBlock),
		filepath.Join(fakeCertsDir, "server.key"): pk.PEM(),
	}
	if err := os.Mkdir(fakeCertsDir, os.ModePerm); err != nil {
		return fmt.Errorf("failed to create the certs directory %s, err: %v", fakeCertsDir, err)
	}
	for path, content := range fileContents {
		if err := os.WriteFile(path, content, os.ModePerm); err != nil {
			return fmt.Errorf("failed to create the certificate file %s, err: %v", path, err)
		}
	}
	return nil
}

func TestRotateCert(t *testing.T) {
	handler := certs.GetHandler(certs.HandlerTypeX509)
	caHandler := certs.GetCAHandler(certs.CAHandlerTypeX509)
	caKey, err := caHandler.GenPrivateKey()
	require.NoError(t, err)
	ca, err := caHandler.NewSelfSigned(caKey)
	require.NoError(t, err)
	usages := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}

	var signed atomic.Int32
	var badReply atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if badReply.Load() {
			_, _ = w.Write([]byte("not a certificate"))
			return
		}
		csr, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cert, err := handler.SignCerts(certs.SignCertsOptionsWithCSR(csr, ca.Bytes, caKey.DER(), usages, time.Hour))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		signed.Add(1)
		_, _ = w.Write(cert.Bytes)
	}))
	defer server.Close()

	oldKey, err := handler.GenPrivateKey()
	require.NoError(t, err)
	csr, err := handler.CreateCSR(pkix.Name{CommonName: "system:node:testnode"}, oldKey, nil)
	require.NoError(t, err)
	oldCert, err := handler.SignCerts(certs.SignCertsOptionsWithCSR(csr.Bytes, ca.Bytes, caKey.DER(), usages, time.Hour))
	require.NoError(t, err)
	oldCertPEM := pem.EncodeToMemory(oldCert)
	oldLeaf, err := x509.ParseCertificate(oldCert.Bytes)
	require.NoError(t, err)

	newCertManager := func(t *testing.T) *CertManager {
		dir := t.TempDir()
		cm := &CertManager{
			NodeName: "testnode",
			caFile:   filepath.Join(dir, "ca.crt"),
			certFile: filepath.Join(dir, "server.crt"),
			keyFile:  filepath.Join(dir, "server.key"),
			certURL:  server.URL + constants.DefaultCertURL,
			Done:     make(chan struct{}, 1),
		}
		serverCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		require.NoError(t, os.WriteFile(cm.caFile, serverCA, 0600))
		require.NoError(t, os.WriteFile(cm.certFile, oldCertPEM, 0600))
		require.NoError(t, os.WriteFile(cm.keyFile, oldKey.PEM(), 0600))
		return cm
	}

	requireOldPair := func(t *testing.T, cm *CertManager) {
		current, err := cm.getCurrent()
		require.NoError(t, err)
		require.Equal(t, oldLeaf.SerialNumber, current.Leaf.SerialNumber)
		certPEM, err := os.ReadFile(cm.certFile)
		require.NoError(t, err)
		require.Equal(t, oldCertPEM, certPEM)
	}

	t.Run("rotate the cert and key", func(t *testing.T) {
		cm := newCertManager(t)

		ok, err := cm.rotateCert()
		require.NoError(t, err)
		require.True(t, ok)
		require.Len(t, cm.Done, 1)
		current, err := cm.getCurrent()
		require.NoError(t, err)
		require.NotEqual(t, oldLeaf.SerialNumber, current.Leaf.SerialNumber)
	})

	t.Run("failed key write keeps the current cert and key", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write read-only files")
		}
		cm := newCertManager(t)
		require.NoError(t, os.Chmod(cm.keyFile, 0400))
		t.Cleanup(func() { _ = os.Chmod(cm.keyFile, 0600) })
		before := signed.Load()

		ok, err := cm.rotateCert()
		require.NoError(t, err)
		require.False(t, ok)
		require.Equal(t, before+1, signed.Load())
		require.Empty(t, cm.Done)
		requireOldPair(t, cm)
	})

	t.Run("unusable cert from the cloudcore is not saved", func(t *testing.T) {
		cm := newCertManager(t)
		badReply.Store(true)
		defer badReply.Store(false)

		ok, err := cm.rotateCert()
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, cm.Done)
		requireOldPair(t, cm)
	})

	newPair := func(t *testing.T, cn string) ([]byte, []byte) {
		key, err := handler.GenPrivateKey()
		require.NoError(t, err)
		csr, err := handler.CreateCSR(pkix.Name{CommonName: cn}, key, nil)
		require.NoError(t, err)
		cert, err := handler.SignCerts(certs.SignCertsOptionsWithCSR(csr.Bytes, ca.Bytes, caKey.DER(), usages, time.Hour))
		require.NoError(t, err)
		return cert.Bytes, key.DER()
	}

	t.Run("cert for another node is not saved", func(t *testing.T) {
		cm := newCertManager(t)
		certDER, keyDER := newPair(t, "system:node:other")

		err := cm.saveCertAndKey(certDER, keyDER)
		require.ErrorContains(t, err, "does not match node name testnode")
		requireOldPair(t, cm)
	})

	t.Run("unreadable old cert stops before writing", func(t *testing.T) {
		cm := newCertManager(t)
		cm.certFile = t.TempDir()
		certDER, keyDER := newPair(t, "system:node:testnode")

		err := cm.saveCertAndKey(certDER, keyDER)
		require.ErrorContains(t, err, "failed to read the certificate file")
		keyPEM, err := os.ReadFile(cm.keyFile)
		require.NoError(t, err)
		require.Equal(t, oldKey.PEM(), keyPEM)
	})

	t.Run("failed first save removes the new cert", func(t *testing.T) {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("needs directory permissions that deny writes")
		}
		keyDir := t.TempDir()
		require.NoError(t, os.Chmod(keyDir, 0500))
		t.Cleanup(func() { _ = os.Chmod(keyDir, 0700) })
		cm := &CertManager{
			NodeName: "testnode",
			certFile: filepath.Join(t.TempDir(), "server.crt"),
			keyFile:  filepath.Join(keyDir, "server.key"),
		}
		certDER, keyDER := newPair(t, "system:node:testnode")

		err := cm.saveCertAndKey(certDER, keyDER)
		require.ErrorContains(t, err, "failed to save the certificate key file")
		_, err = os.Stat(cm.certFile)
		require.True(t, os.IsNotExist(err))
	})
}
