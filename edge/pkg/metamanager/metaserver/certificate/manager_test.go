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

package certificate

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/util/cert"
	"k8s.io/client-go/util/certificate"

	"github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
)

// fakeCloud serves a CA through fetchCA and counts the calls.
type fakeCloud struct {
	mu    sync.Mutex
	ca    []byte
	err   error
	calls int
}

func (f *fakeCloud) fetch() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.ca, f.err
}

func (f *fakeCloud) set(ca []byte, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ca, f.err = ca, err
}

func (f *fakeCloud) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type fakeManager struct {
	certificate.Manager
	mu   sync.Mutex
	cert *tls.Certificate
}

func (m *fakeManager) Current() *tls.Certificate {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cert
}

func newCA(t *testing.T, host string) []byte {
	t.Helper()
	certPEM, _, err := cert.GenerateSelfSignedCertKey(host, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM
}

func poolOf(t *testing.T, data []byte) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatal("bad PEM")
	}
	return pool
}

func setup(t *testing.T, saved []byte) (*ServerCertificateManager, *fakeCloud, chan struct{}) {
	t.Helper()
	cloudconnection.SetConnected(false)
	stop := make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		cloudconnection.SetConnected(false)
	})

	dir := t.TempDir()
	if saved != nil {
		if err := os.WriteFile(filepath.Join(dir, "ca.crt"), saved, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cloud := &fakeCloud{}
	scm := &ServerCertificateManager{
		Manager:      &fakeManager{},
		certDir:      dir,
		fetchCA:      cloud.fetch,
		pollInterval: 5 * time.Millisecond,
		logInterval:  20 * time.Millisecond,
	}
	return scm, cloud, stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWaitForCAReadyOfflineWithSavedCA(t *testing.T) {
	saved := newCA(t, "saved")
	scm, cloud, stop := setup(t, saved)

	if err := scm.WaitForCAReady(stop); err != nil {
		t.Fatal(err)
	}
	if !scm.ClientCAs().Equal(poolOf(t, saved)) {
		t.Fatal("saved CA not used")
	}
	time.Sleep(50 * time.Millisecond)
	if n := cloud.count(); n != 0 {
		t.Fatalf("fetched %d times while offline", n)
	}

	// A newer CA is taken after the reconnect.
	newer := newCA(t, "newer")
	cloud.set(newer, nil)
	cloudconnection.SetConnected(true)
	eventually(t, "newer CA in use", func() bool { return scm.ClientCAs().Equal(poolOf(t, newer)) })
	eventually(t, "newer CA saved", func() bool {
		data, _ := os.ReadFile(scm.caFile())
		return bytes.Equal(data, newer)
	})
}

func TestWaitForCAReadyFetchesOncePerConnection(t *testing.T) {
	scm, cloud, stop := setup(t, newCA(t, "saved"))
	cloud.set(newCA(t, "cloud"), nil)
	if err := scm.WaitForCAReady(stop); err != nil {
		t.Fatal(err)
	}

	cloudconnection.SetConnected(true)
	eventually(t, "first fetch", func() bool { return cloud.count() == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := cloud.count(); n != 1 {
		t.Fatalf("fetched %d times during one connection", n)
	}

	// A reconnect shorter than the poll interval is seen too.
	cloudconnection.SetConnected(false)
	cloudconnection.SetConnected(true)
	eventually(t, "fetch after reconnect", func() bool { return cloud.count() == 2 })
}

func TestWaitForCAReadyWithoutSavedCA(t *testing.T) {
	for name, saved := range map[string][]byte{"missing": nil, "corrupt": []byte("not a certificate")} {
		t.Run(name, func(t *testing.T) {
			scm, cloud, stop := setup(t, saved)
			fromCloud := newCA(t, "cloud")

			done := make(chan error, 1)
			go func() { done <- scm.WaitForCAReady(stop) }()

			// Offline for longer than several log intervals: keeps waiting.
			select {
			case err := <-done:
				t.Fatalf("returned while offline: %v", err)
			case <-time.After(100 * time.Millisecond):
			}

			// A failed fetch does not end the wait.
			cloud.set(nil, errors.New("timeout"))
			cloudconnection.SetConnected(true)
			eventually(t, "failed fetch", func() bool { return cloud.count() > 0 })
			select {
			case err := <-done:
				t.Fatalf("returned after a failed fetch: %v", err)
			case <-time.After(20 * time.Millisecond):
			}

			cloud.set(fromCloud, nil)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting after the CA was fetched")
			}
			if !scm.ClientCAs().Equal(poolOf(t, fromCloud)) {
				t.Fatal("fetched CA not used")
			}
			data, err := os.ReadFile(scm.caFile())
			if err != nil || !bytes.Equal(data, fromCloud) {
				t.Fatalf("fetched CA not saved: %v", err)
			}
		})
	}
}

func TestWaitForCAReadyKeepsCAOnBadFetch(t *testing.T) {
	saved := newCA(t, "saved")
	scm, cloud, stop := setup(t, saved)
	cloud.set([]byte("garbage"), nil)
	if err := scm.WaitForCAReady(stop); err != nil {
		t.Fatal(err)
	}
	cloudconnection.SetConnected(true)
	eventually(t, "fetch", func() bool { return cloud.count() > 0 })
	time.Sleep(20 * time.Millisecond)
	if !scm.ClientCAs().Equal(poolOf(t, saved)) {
		t.Fatal("saved CA replaced by a bad one")
	}
	if data, _ := os.ReadFile(scm.caFile()); !bytes.Equal(data, saved) {
		t.Fatal("saved CA file overwritten")
	}
}

func TestWaitsEndOnStop(t *testing.T) {
	scm, _, _ := setup(t, nil)
	stop := make(chan struct{})
	done := make(chan error, 2)
	go func() { done <- scm.WaitForCAReady(stop) }()
	go func() { done <- scm.WaitForCertReady(stop) }()
	time.Sleep(50 * time.Millisecond)
	close(stop)
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("no error after stop")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("wait did not end on stop")
		}
	}
}

func TestWaitForCertReady(t *testing.T) {
	scm, _, stop := setup(t, nil)
	m := scm.Manager.(*fakeManager)

	done := make(chan error, 1)
	go func() { done <- scm.WaitForCertReady(stop) }()
	select {
	case err := <-done:
		t.Fatalf("returned without a certificate: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	m.mu.Lock()
	m.cert = &tls.Certificate{}
	m.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting with a certificate")
	}
}

// A serving certificate saved before is used at once, without the cloud.
func TestSavedServingCertificateUsedOffline(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM, err := cert.GenerateSelfSignedCertKey("127.0.0.1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pairNamePrefix+"-current.pem"), append(certPEM, keyPEM...), 0o600); err != nil {
		t.Fatal(err)
	}
	scm, err := NewServerCertificateManager(nil, "node", nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := scm.WaitForCertReady(make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	if scm.Current() == nil {
		t.Fatal("saved serving certificate not loaded")
	}
}
