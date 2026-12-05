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

package config

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/api/apis/componentconfig/cloudcore/v1alpha1"
)

func TestInitConfigure(t *testing.T) {
	writeFile := func(t *testing.T, name string, data []byte) string {
		file := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(file, data, 0600))
		return file
	}
	writePEMFile := func(t *testing.T, name string, der []byte) string {
		return writeFile(t, name, pem.EncodeToMemory(&pem.Block{Type: "TEST", Bytes: der}))
	}
	missingFile := filepath.Join(t.TempDir(), "missing")

	cases := map[string]struct {
		caFile, certFile, keyFile string
		wantCa, wantCert, wantKey []byte
	}{
		"PEM files": {
			caFile:   writePEMFile(t, "ca.crt", []byte("ca")),
			certFile: writePEMFile(t, "server.crt", []byte("cert")),
			keyFile:  writePEMFile(t, "server.key", []byte("key")),
			wantCa:   []byte("ca"),
			wantCert: []byte("cert"),
			wantKey:  []byte("key"),
		},
		"missing files": {
			caFile:   missingFile,
			certFile: missingFile,
			keyFile:  missingFile,
		},
		"empty CA file": {
			caFile:   writeFile(t, "ca.crt", nil),
			certFile: writePEMFile(t, "server.crt", []byte("cert")),
			keyFile:  writePEMFile(t, "server.key", []byte("key")),
			wantCert: []byte("cert"),
			wantKey:  []byte("key"),
		},
		"CA file without a PEM block": {
			caFile:   writeFile(t, "ca.der", []byte("ca")),
			certFile: missingFile,
			keyFile:  missingFile,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			once = sync.Once{}
			InitConfigure(&v1alpha1.CloudStream{
				TLSTunnelCAFile:         tc.caFile,
				TLSTunnelCertFile:       tc.certFile,
				TLSTunnelPrivateKeyFile: tc.keyFile,
			})
			assert.Equal(t, tc.wantCa, Config.Ca)
			assert.Equal(t, tc.wantCert, Config.Cert)
			assert.Equal(t, tc.wantKey, Config.Key)
		})
	}
}
