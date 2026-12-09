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

package edge

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/common"
	"github.com/kubeedge/kubeedge/pkg/viaduct/pkg/api"
)

// writeBaseConfig writes a default edgecore.yaml whose database lives in dir,
// so that validation does not touch the host, and returns its path.
func writeBaseConfig(t *testing.T, dir string) string {
	t.Helper()
	cfg := v1alpha2.NewDefaultEdgeCoreConfig()
	cfg.DataBase.DataSource = filepath.Join(dir, "edgecore.db")
	cfg.Modules.Edged.HostnameOverride = "existing-node"
	path := filepath.Join(dir, "edgecore.yaml")
	require.NoError(t, cfg.WriteTo(path))
	return path
}

func readConfig(t *testing.T, path string) *v1alpha2.EdgeCoreConfig {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	cfg := &v1alpha2.EdgeCoreConfig{}
	require.NoError(t, yaml.Unmarshal(b, cfg))
	return cfg
}

func TestCreateEdgeConfigFiles(t *testing.T) {
	baseOpt := func() *common.JoinOptions {
		opt := newOption()
		opt.CloudCoreIPPort = "10.0.0.1:10000"
		opt.Token = "token"
		return opt
	}

	tests := []struct {
		name    string
		modify  func(opt *common.JoinOptions)
		wantErr string
		check   func(t *testing.T, cfg *v1alpha2.EdgeCoreConfig)
	}{
		{
			name: "websocket with default cert port keeps existing settings",
			check: func(t *testing.T, cfg *v1alpha2.EdgeCoreConfig) {
				assert.Equal(t, "existing-node", cfg.Modules.Edged.HostnameOverride)
				assert.Equal(t, "token", cfg.Modules.EdgeHub.Token)
				assert.Equal(t, "https://10.0.0.1:10002", cfg.Modules.EdgeHub.HTTPServer)
				assert.True(t, cfg.Modules.EdgeHub.WebSocket.Enable)
				assert.False(t, cfg.Modules.EdgeHub.Quic.Enable)
				assert.Equal(t, "10.0.0.1:10000", cfg.Modules.EdgeHub.WebSocket.Server)
				assert.Equal(t, "10.0.0.1:10001", cfg.Modules.EdgeHub.Quic.Server)
				assert.Equal(t, "10.0.0.1:10004", cfg.Modules.EdgeStream.TunnelServer)
			},
		},
		{
			name: "quic with custom cert port, node name, runtime endpoint and labels",
			modify: func(opt *common.JoinOptions) {
				opt.HubProtocol = api.ProtocolTypeQuic
				opt.CloudCoreIPPort = "10.0.0.1:10001"
				opt.CertPort = "20002"
				opt.EdgeNodeName = "edge-1"
				opt.RemoteRuntimeEndpoint = "unix:///run/test.sock"
				opt.Labels = []string{"a=b", "c"}
			},
			check: func(t *testing.T, cfg *v1alpha2.EdgeCoreConfig) {
				assert.Equal(t, "edge-1", cfg.Modules.Edged.HostnameOverride)
				assert.Equal(t, "https://10.0.0.1:20002", cfg.Modules.EdgeHub.HTTPServer)
				assert.True(t, cfg.Modules.EdgeHub.Quic.Enable)
				assert.False(t, cfg.Modules.EdgeHub.WebSocket.Enable)
				assert.Equal(t, "10.0.0.1:10001", cfg.Modules.EdgeHub.Quic.Server)
				assert.Equal(t, "10.0.0.1:10000", cfg.Modules.EdgeHub.WebSocket.Server)
				assert.Equal(t, "unix:///run/test.sock", cfg.Modules.Edged.TailoredKubeletConfig.ContainerRuntimeEndpoint)
				assert.Equal(t, "unix:///run/test.sock", cfg.Modules.Edged.TailoredKubeletConfig.ImageServiceEndpoint)
				assert.Equal(t, map[string]string{"a": "b", "c": ""}, cfg.Modules.Edged.NodeLabels)
			},
		},
		{
			name: "sets are merged into the config",
			modify: func(opt *common.JoinOptions) {
				opt.Sets = []string{"modules.edgeStream.enable=true"}
			},
			check: func(t *testing.T, cfg *v1alpha2.EdgeCoreConfig) {
				assert.True(t, cfg.Modules.EdgeStream.Enable)
			},
		},
		{
			name: "unknown field in sets is rejected",
			modify: func(opt *common.JoinOptions) {
				opt.Sets = []string{"modules.edgeStream.noSuchField=true"}
			},
			wantErr: "noSuchField",
		},
		{
			name: "unsupported hub protocol",
			modify: func(opt *common.JoinOptions) {
				opt.HubProtocol = "tcp"
			},
			wantErr: "unsupported hub of protocol: tcp",
		},
		{
			name: "cloudcore address without port",
			modify: func(opt *common.JoinOptions) {
				opt.CloudCoreIPPort = "10.0.0.1"
			},
			wantErr: "get current host and port failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edgeCoreConfig = nil
			t.Cleanup(func() { edgeCoreConfig = nil })

			path := writeBaseConfig(t, t.TempDir())
			opt := baseOpt()
			if tt.modify != nil {
				tt.modify(opt)
			}

			err := createEdgeConfigFiles(opt, path)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.check(t, readConfig(t, path))
		})
	}
}

func TestSetOSEdgeCoreConfig(t *testing.T) {
	tests := []struct {
		driver     string
		wantDriver string
		wantErr    bool
	}{
		{driver: v1alpha2.CGroupDriverSystemd, wantDriver: v1alpha2.CGroupDriverSystemd},
		{driver: v1alpha2.CGroupDriverCGroupFS, wantDriver: v1alpha2.CGroupDriverCGroupFS},
		{driver: "invalid", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.driver, func(t *testing.T) {
			cfg := v1alpha2.NewDefaultEdgeCoreConfig()
			cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver = "unchanged"
			opt := newOption()
			opt.CGroupDriver = tt.driver

			err := setOSEdgeCoreConfig(opt, cfg)
			if runtime.GOOS == "windows" {
				// keadm join on Windows has no cgroup driver option.
				require.NoError(t, err)
				assert.Equal(t, "unchanged", cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver)
				return
			}
			if tt.wantErr {
				assert.EqualError(t, err, "unsupported CGroupDriver: invalid")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantDriver, cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver)
		})
	}
}

func TestAddJoinOtherFlags(t *testing.T) {
	cmd := NewEdgeJoin()
	flags := cmd.Flags()

	shorthands := map[string]string{
		common.FlagNameCloudCoreIPPort:       "e",
		common.FlagNameEdgeNodeName:          "i",
		common.FlagNameRemoteRuntimeEndpoint: "p",
		common.FlagNameToken:                 "t",
		common.FlagNameCertPort:              "s",
		common.FlagNameLabels:                "l",
	}
	for name, short := range shorthands {
		f := flags.Lookup(name)
		require.NotNil(t, f, "flag %s", name)
		assert.Equal(t, short, f.Shorthand, "flag %s", name)
	}
	for _, name := range []string{common.FlagNameKubeEdgeVersion, common.FlagNameCertPath,
		common.HubProtocol, common.FlagNameSet, common.FlagNameTarballPath} {
		assert.NotNil(t, flags.Lookup(name), "flag %s", name)
	}

	required := flags.Lookup(common.FlagNameCloudCoreIPPort).Annotations[cobra.BashCompOneRequiredFlag]
	assert.Equal(t, []string{"true"}, required)
	assert.Equal(t, api.ProtocolTypeWS, flags.Lookup(common.HubProtocol).DefValue)

	osFlags := []string{common.FlagNameCGroupDriver, common.FlagNameImageRepository,
		common.FlagNamePreRun, common.FlagNamePostRun}
	if runtime.GOOS == "windows" {
		osFlags = []string{"log-file", "download-repo"}
	}
	for _, name := range osFlags {
		assert.NotNil(t, flags.Lookup(name), "flag %s", name)
	}
}
