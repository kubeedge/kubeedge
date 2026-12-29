/*
Copyright 2026 The KubeEdge Authors.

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
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metaserverconfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/config"
	kefeatures "github.com/kubeedge/kubeedge/pkg/features"
)

func generateTestCAAndLeaf(t *testing.T, cn string, serial int64) ([]byte, *x509.Certificate) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial + 100),
		Subject:      pkix.Name{CommonName: "client-" + cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	require.NoError(t, err)
	leafCert, err := x509.ParseCertificate(leafDER)
	require.NoError(t, err)

	return caPEM, leafCert
}

func TestMakeTLSConfigFromCAFileInvalidContentReturnsErrorWithoutPanic(t *testing.T) {
	ls := &MetaServer{}
	dir := t.TempDir()

	t.Run("missing CA file", func(t *testing.T) {
		cfg, err := ls.makeTLSConfigFromCAFile(filepath.Join(dir, "missing.crt"))
		require.ErrorContains(t, err, "read CA failed")
		assert.Nil(t, cfg)
	})

	for _, tc := range []struct {
		name    string
		content []byte
	}{
		{name: "empty file", content: nil},
		{name: "non-pem garbage", content: []byte("not-a-pem-certificate")},
		{name: "non-certificate pem block", content: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: []byte("dummy")})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caPath := filepath.Join(dir, tc.name+".crt")
			require.NoError(t, os.WriteFile(caPath, tc.content, 0600))

			cfg, err := ls.makeTLSConfigFromCAFile(caPath)
			require.Error(t, err)
			assert.Nil(t, cfg)
		})
	}
}

func TestMakeTLSConfigFromCAFileLoadsAllCertsInBundle(t *testing.T) {
	ca1PEM, leaf1 := generateTestCAAndLeaf(t, "ca-one", 1)
	ca2PEM, leaf2 := generateTestCAAndLeaf(t, "ca-two", 2)

	bundlePath := filepath.Join(t.TempDir(), "ca.crt")
	bundle := append(append([]byte{}, ca1PEM...), ca2PEM...)
	require.NoError(t, os.WriteFile(bundlePath, bundle, 0600))

	ls := &MetaServer{}
	cfg, err := ls.makeTLSConfigFromCAFile(bundlePath)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.NotNil(t, cfg.ClientCAs)

	_, err = leaf1.Verify(x509.VerifyOptions{
		Roots:     cfg.ClientCAs,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	assert.NoError(t, err, "first CA certificate in bundle should verify client cert")

	_, err = leaf2.Verify(x509.VerifyOptions{
		Roots:     cfg.ClientCAs,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	assert.NoError(t, err, "second CA certificate in bundle must not be truncated")
}

func TestBuildAuthAndBuildHandlerChainRejectNilAuth(t *testing.T) {
	oldKeyFiles := metaserverconfig.Config.ServiceAccountKeyFiles
	t.Cleanup(func() {
		metaserverconfig.Config.ServiceAccountKeyFiles = oldKeyFiles
	})

	metaserverconfig.Config.ServiceAccountKeyFiles = []string{filepath.Join(t.TempDir(), "missing.pub")}
	authCfg, err := buildAuth()
	require.Error(t, err)
	assert.Nil(t, authCfg)

	oldGate := kefeatures.DefaultFeatureGate.Enabled(kefeatures.RequireAuthorization)
	require.NoError(t, kefeatures.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
		string(kefeatures.RequireAuthorization): true,
	}))
	t.Cleanup(func() {
		_ = kefeatures.DefaultMutableFeatureGate.SetFromMap(map[string]bool{
			string(kefeatures.RequireAuthorization): oldGate,
		})
	})

	ls := NewMetaServer()
	assert.Nil(t, ls.Auth)
	require.Error(t, ls.prepareServer())

	handler := BuildHandlerChain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), ls)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/pods", nil)
	rec := httptest.NewRecorder()
	require.NotPanics(t, func() {
		handler.ServeHTTP(rec, req)
	})
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}
