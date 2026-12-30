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

package edge

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	"github.com/kubeedge/api/apis/common/constants"
	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2/validation"
	apiutil "github.com/kubeedge/api/apis/util"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/common"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/helm"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/util"
	pkgutil "github.com/kubeedge/kubeedge/pkg/util"
	"github.com/kubeedge/kubeedge/pkg/version"
	"github.com/kubeedge/kubeedge/pkg/viaduct/pkg/api"
)

var (
	edgeJoinDescription = `
"keadm join" command bootstraps KubeEdge's worker node (at the edge) component.
It will also connect with cloud component to receive
further instructions and forward telemetry data from
devices to cloud
`
	edgeJoinExample = `
keadm join --cloudcore-ipport=<ip:port address> --edgenode-name=<unique string as edge identifier>

  - For this command --cloudcore-ipport flag is a required option
  - This command will download and install the default version of pre-requisites and KubeEdge

keadm join --cloudcore-ipport=10.20.30.40:10000 --edgenode-name=testing123 --kubeedge-version=v` + common.DefaultKubeEdgeVersion + `
`
)

var edgeCoreConfig *v1alpha2.EdgeCoreConfig

func NewEdgeJoin() *cobra.Command {
	joinOptions := newOption()
	step := common.NewStep()
	cmd := &cobra.Command{
		Use:          "join",
		Short:        "Bootstraps edge component. Checks and install (if required) the pre-requisites. Execute it on any edge node machine you wish to join",
		Long:         edgeJoinDescription,
		Example:      edgeJoinExample,
		SilenceUsage: true,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if joinOptions.PreRun != "" {
				step.Printf("Executing pre-run script: %s\n", joinOptions.PreRun)
				if err := util.RunScript(joinOptions.PreRun); err != nil {
					return err
				}
			}
			step.Printf("Check KubeEdge edgecore process status")
			running, err := util.IsKubeEdgeProcessRunning(constants.KubeEdgeBinaryName)
			if err != nil {
				return fmt.Errorf("check KubeEdge edgecore process status failed: %v", err)
			}
			if running {
				return fmt.Errorf("EdgeCore is already running on this node, please run reset to clean up first")
			}

			step.Printf("Check if the management directory is clean")
			if _, err := os.Stat(constants.KubeEdgePath); err != nil {
				if !os.IsNotExist(err) {
					return fmt.Errorf("Stat management directory %s failed: %v", constants.KubeEdgePath, err)
				}
			} else {
				entries, err := os.ReadDir(constants.KubeEdgePath)
				if err != nil {
					return fmt.Errorf("read management directory %s failed: %v", constants.KubeEdgePath, err)
				}
				if len(entries) > 0 {
					return fmt.Errorf("the management directory %s is not clean, please remove it first", constants.KubeEdgePath)
				}
			}

			step.Printf("Check if the node name is valid")
			return isNodeExist(joinOptions)
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			ver, err := util.GetCurrentVersion(joinOptions.KubeEdgeVersion)
			if err != nil {
				return fmt.Errorf("edge node join failed: %v", err)
			}
			joinOptions.KubeEdgeVersion = ver

			if err := join(joinOptions, step); err != nil {
				return fmt.Errorf("edge node join failed: %v", err)
			}

			return nil
		},
		PostRunE: func(_ *cobra.Command, _ []string) error {
			if joinOptions.PostRun != "" {
				fmt.Printf("Executing post-run script: %s\n", joinOptions.PostRun)
				if err := util.RunScript(joinOptions.PostRun); err != nil {
					fmt.Printf("Execute post-run script: %s failed: %v\n", joinOptions.PostRun, err)
				}
			}
			return nil
		},
	}

	AddJoinOtherFlags(cmd, joinOptions)
	return cmd
}

// AddJoinOtherFlags adds the keadm join flags to cmd.
func AddJoinOtherFlags(cmd *cobra.Command, joinOptions *common.JoinOptions) {
	cmd.Flags().StringVar(&joinOptions.KubeEdgeVersion, common.FlagNameKubeEdgeVersion, joinOptions.KubeEdgeVersion,
		"Use this key to download and use the required KubeEdge version")
	cmd.Flags().Lookup(common.FlagNameKubeEdgeVersion).NoOptDefVal = joinOptions.KubeEdgeVersion

	cmd.Flags().StringVar(&joinOptions.CertPath, common.FlagNameCertPath, joinOptions.CertPath,
		fmt.Sprintf("The certPath used by edgecore, the default value is %s", constants.DefaultCertPath))

	cmd.Flags().StringVarP(&joinOptions.CloudCoreIPPort, common.FlagNameCloudCoreIPPort, "e", joinOptions.CloudCoreIPPort,
		"IP:Port address of KubeEdge CloudCore")

	if err := cmd.MarkFlagRequired(common.FlagNameCloudCoreIPPort); err != nil {
		fmt.Printf("mark flag required failed with error: %v\n", err)
	}

	cmd.Flags().StringVarP(&joinOptions.EdgeNodeName, common.FlagNameEdgeNodeName, "i", joinOptions.EdgeNodeName,
		"KubeEdge Node unique identification string, if flag not used then the command will generate a unique id on its own")

	cmd.Flags().StringVarP(&joinOptions.RemoteRuntimeEndpoint, common.FlagNameRemoteRuntimeEndpoint, "p", joinOptions.RemoteRuntimeEndpoint,
		"KubeEdge Edge Node RemoteRuntimeEndpoint string.")

	cmd.Flags().StringVarP(&joinOptions.Token, common.FlagNameToken, "t", joinOptions.Token,
		"Used for edge to apply for the certificate")

	cmd.Flags().StringVarP(&joinOptions.CertPort, common.FlagNameCertPort, "s", joinOptions.CertPort,
		"The port where to apply for the edge certificate")

	cmd.Flags().StringSliceVarP(&joinOptions.Labels, common.FlagNameLabels, "l", joinOptions.Labels,
		"Use this key to set the customized labels for node, you can input customized labels like key1=value1,key2=value2")

	cmd.Flags().StringVar(&joinOptions.HubProtocol, common.HubProtocol, joinOptions.HubProtocol,
		"Use this key to decide which communication protocol the edge node adopts.")

	cmd.Flags().StringArrayVar(&joinOptions.Sets, common.FlagNameSet, joinOptions.Sets,
		"Set values on the command line (can specify multiple or separate values with commas: key1=val1,key2=val2)")

	addJoinOSFlags(cmd, joinOptions)
}

func newOption() *common.JoinOptions {
	joinOptions := &common.JoinOptions{}
	joinOptions.CGroupDriver = v1alpha2.CGroupDriverCGroupFS
	joinOptions.CertPath = constants.DefaultCertPath
	joinOptions.RemoteRuntimeEndpoint = constants.DefaultRemoteRuntimeEndpoint
	joinOptions.HubProtocol = api.ProtocolTypeWS
	return joinOptions
}

func createDirs() error {
	// Create management directory
	if err := os.MkdirAll(constants.KubeEdgePath, os.ModePerm); err != nil {
		return fmt.Errorf("create %s folder path failed: %v", constants.KubeEdgePath, err)
	}
	// Create config directory
	if err := os.MkdirAll(util.KubeEdgeConfigDir, os.ModePerm); err != nil {
		return fmt.Errorf("create %s folder path failed: %v", util.KubeEdgeConfigDir, err)
	}
	// Create log directory
	if err := os.MkdirAll(constants.KubeEdgeLogPath, os.ModePerm); err != nil {
		return fmt.Errorf("create %s folder path failed: %v", constants.KubeEdgeLogPath, err)
	}
	// Create resource directory
	if err := os.MkdirAll(common.KubeEdgeSocketPath, os.ModePerm); err != nil {
		return fmt.Errorf("create %s folder path failed: %v", common.KubeEdgeSocketPath, err)
	}
	return nil
}

func setEdgedNodeLabels(opt *common.JoinOptions) map[string]string {
	labelsMap := make(map[string]string)
	for _, label := range opt.Labels {
		arr := strings.SplitN(label, "=", 2)
		if arr[0] == "" {
			continue
		}

		if len(arr) > 1 {
			labelsMap[arr[0]] = arr[1]
		} else {
			labelsMap[arr[0]] = ""
		}
	}
	return labelsMap
}

// createEdgeConfigFiles builds the edgecore configuration from the join options,
// starting from the existing file at configFilePath if there is one, and writes it there.
func createEdgeConfigFiles(opt *common.JoinOptions, configFilePath string) error {
	_, err := os.Stat(configFilePath)
	if err == nil || os.IsExist(err) {
		klog.Infoln("Read existing configuration file")
		b, err := os.ReadFile(configFilePath)
		if err != nil {
			return err
		}
		if err := yaml.Unmarshal(b, &edgeCoreConfig); err != nil {
			return err
		}
	}
	if edgeCoreConfig == nil {
		klog.Infoln("The configuration does not exist or the parsing fails, and the default configuration is generated")
		edgeCoreConfig = v1alpha2.NewDefaultEdgeCoreConfig()
	}

	edgeCoreConfig.EdgeCoreVersion = version.Get().String()
	// TODO: remove this after release 1.14
	// this is for keeping backward compatibility
	// don't save token in configuration edgecore.yaml
	if opt.Token != "" {
		edgeCoreConfig.Modules.EdgeHub.Token = opt.Token
	}
	if opt.EdgeNodeName != "" {
		edgeCoreConfig.Modules.Edged.HostnameOverride = opt.EdgeNodeName
	}

	if err := setOSEdgeCoreConfig(opt, edgeCoreConfig); err != nil {
		return err
	}

	if opt.RemoteRuntimeEndpoint != "" {
		edgeCoreConfig.Modules.Edged.TailoredKubeletConfig.ContainerRuntimeEndpoint = opt.RemoteRuntimeEndpoint
		edgeCoreConfig.Modules.Edged.TailoredKubeletConfig.ImageServiceEndpoint = opt.RemoteRuntimeEndpoint
	}

	host, _, err := net.SplitHostPort(opt.CloudCoreIPPort)
	if err != nil {
		return fmt.Errorf("get current host and port failed: %v", err)
	}
	if opt.CertPort != "" {
		edgeCoreConfig.Modules.EdgeHub.HTTPServer = "https://" + net.JoinHostPort(host, opt.CertPort)
	} else {
		edgeCoreConfig.Modules.EdgeHub.HTTPServer = "https://" + net.JoinHostPort(host, "10002")
	}

	switch opt.HubProtocol {
	case api.ProtocolTypeQuic:
		edgeCoreConfig.Modules.EdgeHub.Quic.Enable = true
		edgeCoreConfig.Modules.EdgeHub.WebSocket.Enable = false
		edgeCoreConfig.Modules.EdgeHub.Quic.Server = opt.CloudCoreIPPort
		edgeCoreConfig.Modules.EdgeHub.WebSocket.Server = net.JoinHostPort(host, strconv.Itoa(constants.DefaultWebSocketPort))
	case api.ProtocolTypeWS:
		edgeCoreConfig.Modules.EdgeHub.Quic.Enable = false
		edgeCoreConfig.Modules.EdgeHub.WebSocket.Enable = true
		edgeCoreConfig.Modules.EdgeHub.Quic.Server = net.JoinHostPort(host, strconv.Itoa(constants.DefaultQuicPort))
		edgeCoreConfig.Modules.EdgeHub.WebSocket.Server = opt.CloudCoreIPPort
	default:
		return fmt.Errorf("unsupported hub of protocol: %s", opt.HubProtocol)
	}
	edgeCoreConfig.Modules.EdgeStream.TunnelServer = net.JoinHostPort(host, strconv.Itoa(constants.DefaultTunnelPort))

	if len(opt.Labels) > 0 {
		edgeCoreConfig.Modules.Edged.NodeLabels = setEdgedNodeLabels(opt)
	}

	if len(opt.Sets) > 0 {
		data, err := yaml.Marshal(edgeCoreConfig)
		if err != nil {
			return err
		}
		mergedData, err := helm.MergeSetsToBytes(data, opt.Sets)
		if err != nil {
			return fmt.Errorf("failed to merge sets to edgecore's config with err:%v", err)
		}
		edgeConfigure := &v1alpha2.EdgeCoreConfig{}
		//Check if there are any unknown fields in the set.
		if err := yaml.UnmarshalStrict(mergedData, edgeConfigure); err != nil {
			return err
		}
		edgeCoreConfig = edgeConfigure
	}

	if errs := validation.ValidateEdgeCoreConfiguration(edgeCoreConfig); len(errs) > 0 {
		return errors.New(pkgutil.SpliceErrors(errs.ToAggregate().Errors()))
	}
	return edgeCoreConfig.WriteTo(configFilePath)
}

func createBootstrapFile(opt *common.JoinOptions) error {
	bootstrapFile := constants.BootstrapFile

	// write token to bootstrap-edgecore.conf file
	token := []byte(opt.Token)
	return os.WriteFile(bootstrapFile, token, 0640)
}

func isNodeExist(opt *common.JoinOptions) error {
	var nodeName string
	if opt.EdgeNodeName != "" {
		nodeName = opt.EdgeNodeName
	} else {
		nodeName = apiutil.GetHostname()
	}

	queryPara := fmt.Sprintf("/node/%s", nodeName)
	host, _, err := net.SplitHostPort(opt.CloudCoreIPPort)
	if err != nil {
		return errors.Errorf("get current host and port failed: %v", err)
	}

	var url string
	if opt.CertPort != "" {
		url = "https://" + net.JoinHostPort(host, opt.CertPort) + queryPara
	} else {
		url = "https://" + net.JoinHostPort(host, "10002") + queryPara
	}

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	resp, err := client.Get(url)
	if err != nil {
		return errors.Errorf("error making request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil
	}

	return errors.New("node already exists or internal error occurred, cannot register again")
}
