/*
Copyright 2020 The KubeEdge Authors.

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
	"errors"
	"io/fs"
	"sync"

	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/componentconfig/cloudcore/v1alpha1"
	"github.com/kubeedge/kubeedge/pkg/security/certs"
)

var Config Configure
var once sync.Once

type Configure struct {
	v1alpha1.CloudStream
	Ca   []byte
	Cert []byte
	Key  []byte
}

func InitConfigure(stream *v1alpha1.CloudStream) {
	once.Do(func() {
		Config = Configure{
			CloudStream: *stream,
		}

		Config.Ca = readPEMFile(stream.TLSTunnelCAFile)
		cert := readPEMFile(stream.TLSTunnelCertFile)
		key := readPEMFile(stream.TLSTunnelPrivateKeyFile)

		if cert != nil && key != nil {
			Config.Cert = cert
			Config.Key = key
		} else if !(cert == nil && key == nil) {
			klog.Exit("Both of tunnelCert and key should be specified!")
		}
	})
}

// readPEMFile returns the DER bytes of a tunnel certificate or key file, or nil
// if the file cannot be loaded, in which case the CloudHub ones are used.
func readPEMFile(file string) []byte {
	block, err := certs.ReadPEMFile(file)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			klog.Warningf("failed to load the tunnel file %s, err: %v", file, err)
		}
		return nil
	}
	return block.Bytes
}
