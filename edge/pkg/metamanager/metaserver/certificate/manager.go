/*
Copyright 2024 The Kubernetes Authors.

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
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	certificates "k8s.io/api/certificates/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/cert"
	"k8s.io/client-go/util/certificate"
	"k8s.io/klog/v2"

	beehivecontext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
)

const (
	pairNamePrefix = "metaserver"

	// CertificatesDir defines default certificate directory
	CertificatesDir = "/etc/kubeedge/pki/metaserver"
)

type ServerCertificateManager struct {
	certificate.Manager

	certDir string
	// fetchCA gets the API server's CA bundle from the cloud.
	fetchCA func() ([]byte, error)
	caPool  atomic.Pointer[x509.CertPool]
	// caData is the CA in caPool; only the goroutine that sets the CA uses it.
	caData []byte

	// pollInterval is how often the CA and serving certificate are checked for.
	pollInterval time.Duration
	// logInterval is how often a wait for them is logged.
	logInterval time.Duration
}

func NewServerCertificateManager(
	kubeClient clientset.Interface,
	nodeName types.NodeName,
	ips []net.IP,
	certDirectory string) (*ServerCertificateManager, error) {
	var clientsetFn certificate.ClientsetFunc
	if kubeClient != nil {
		clientsetFn = func(current *tls.Certificate) (clientset.Interface, error) {
			return kubeClient, nil
		}
	}

	certificateStore, err := certificate.NewFileStore(pairNamePrefix, certDirectory, certDirectory, "", "")
	if err != nil {
		return nil, fmt.Errorf("failed to initialize server certificate store: %v", err)
	}

	getTemplate := func() *x509.CertificateRequest {
		if len(ips) == 0 {
			return nil
		}
		return &x509.CertificateRequest{
			Subject: pkix.Name{
				CommonName:   fmt.Sprintf("system:node:%s", nodeName),
				Organization: []string{"system:nodes"},
			},
			IPAddresses: ips,
		}
	}

	m, err := certificate.NewManager(&certificate.Config{
		Name:        fmt.Sprintf("metaserver-csr-%s", nodeName),
		ClientsetFn: clientsetFn,
		GetTemplate: getTemplate,
		SignerName:  certificates.KubeletServingSignerName,
		Usages: []certificates.KeyUsage{
			certificates.UsageDigitalSignature,
			certificates.UsageKeyEncipherment,
			certificates.UsageServerAuth,
		},
		CertificateStore: certificateStore,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to initialize server certificate manager: %v", err)
	}

	return &ServerCertificateManager{
		Manager:      m,
		certDir:      certDirectory,
		fetchCA:      getKubeAPIServerCA,
		pollInterval: 5 * time.Second,
		logInterval:  4 * time.Minute,
	}, nil
}

// ClientCAs returns the CA pool that verifies client certificates.
func (scm *ServerCertificateManager) ClientCAs() *x509.CertPool {
	return scm.caPool.Load()
}

func (scm *ServerCertificateManager) caFile() string {
	return filepath.Join(scm.certDir, "ca.crt")
}

// WaitForCertReady waits until a valid serving certificate is available,
// either loaded from the store or issued by the cloud. It only gives up when
// stop is closed.
func (scm *ServerCertificateManager) WaitForCertReady(stop <-chan struct{}) error {
	return scm.waitUntil(stop, "serving certificate", func() bool {
		return scm.Current() != nil
	})
}

// WaitForCAReady loads the saved CA or, without one, waits until it is fetched
// from the cloud. It only gives up when stop is closed. The CA is fetched
// again on every new connection to the cloud until stop is closed.
func (scm *ServerCertificateManager) WaitForCAReady(stop <-chan struct{}) error {
	if err := scm.loadSavedCA(); err != nil {
		klog.Warningf("cannot use saved k8s CA %s, fetching it from the cloud: %v", scm.caFile(), err)
	}
	go scm.syncCA(stop)
	return scm.waitUntil(stop, "k8s CA", func() bool {
		return scm.ClientCAs() != nil
	})
}

// syncCA fetches the CA once per connection to the cloud.
func (scm *ServerCertificateManager) syncCA(stop <-chan struct{}) {
	var fetched uint64
	wait.Until(func() {
		connected, connection := cloudconnection.Connection()
		if !connected || connection == fetched {
			return
		}
		if err := scm.updateCA(); err != nil {
			klog.Errorf("update k8s CA failed: %v", err)
			return
		}
		fetched = connection
	}, scm.pollInterval, stop)
}

func (scm *ServerCertificateManager) loadSavedCA() error {
	data, err := os.ReadFile(scm.caFile())
	if err != nil {
		return err
	}
	return scm.setCA(data)
}

func (scm *ServerCertificateManager) updateCA() error {
	data, err := scm.fetchCA()
	if err != nil {
		return err
	}
	if bytes.Equal(data, scm.caData) {
		return nil
	}
	if err := scm.setCA(data); err != nil {
		return err
	}
	if err := cert.WriteCert(scm.caFile(), data); err != nil {
		return fmt.Errorf("save k8s CA failed: %v", err)
	}
	return nil
}

func (scm *ServerCertificateManager) setCA(data []byte) error {
	pool, err := cert.NewPoolFromBytes(data)
	if err != nil {
		return fmt.Errorf("parse k8s CA failed: %v", err)
	}
	scm.caData = data
	scm.caPool.Store(pool)
	return nil
}

// waitUntil polls cond until it is true or stop is closed, logging every
// logInterval that it still waits.
func (scm *ServerCertificateManager) waitUntil(stop <-chan struct{}, what string, cond func() bool) error {
	start := time.Now()
	lastLog := start
	err := wait.PollUntilContextCancel(wait.ContextForChannel(stop), scm.pollInterval, true, func(context.Context) (bool, error) {
		if cond() {
			return true, nil
		}
		if time.Since(lastLog) >= scm.logInterval {
			klog.Warningf("still waiting for %s after %v, cloud connected: %v", what, time.Since(start).Round(time.Second), cloudconnection.IsConnected())
			lastLog = time.Now()
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("stopped while waiting for %s: %v", what, err)
	}
	return nil
}

func getKubeAPIServerCA() ([]byte, error) {
	msg := message.BuildMsg(modules.MetaGroup, "", modules.MetaManagerModuleName, model.ResourceTypeK8sCA, model.QueryOperation, nil)
	resp, err := beehivecontext.SendSync(modules.EdgeHubModuleName, *msg, 1*time.Minute)
	if err != nil {
		return nil, fmt.Errorf("send sync message %s failed: %v", msg.GetResource(), err)
	}

	content, err := resp.GetContentData()
	if err != nil || content == nil {
		return nil, fmt.Errorf("parse message %s failed, err: %v", msg.GetResource(), err)
	}
	return content, nil
}
