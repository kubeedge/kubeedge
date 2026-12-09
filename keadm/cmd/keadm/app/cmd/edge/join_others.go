//go:build !windows

/*
Copyright 2023 The KubeEdge Authors.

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
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/opencontainers/selinux/go-selinux"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/common/constants"
	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/common"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/util"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/util/extsystem"
	"github.com/kubeedge/kubeedge/pkg/containers"
	"github.com/kubeedge/kubeedge/pkg/util/execs"
	"github.com/kubeedge/kubeedge/pkg/util/files"
)

// addJoinOSFlags adds the keadm join flags that only exist on this OS.
func addJoinOSFlags(cmd *cobra.Command, joinOptions *common.JoinOptions) {
	cmd.Flags().StringVar(&joinOptions.CGroupDriver, common.FlagNameCGroupDriver, joinOptions.CGroupDriver,
		"CGroupDriver that uses to manipulate cgroups on the host (cgroupfs or systemd), the default value is cgroupfs")

	cmd.Flags().StringVar(&joinOptions.TarballPath, common.FlagNameTarballPath, joinOptions.TarballPath,
		"Use this key to set the temp directory path for KubeEdge release assets, if not exist, download it")

	cmd.Flags().StringVar(&joinOptions.ImageRepository, common.FlagNameImageRepository, joinOptions.ImageRepository,
		"Use this key to decide which image repository to pull images from")

	cmd.Flags().StringVar(&joinOptions.PreRun, common.FlagNamePreRun, joinOptions.PreRun,
		"Execute the prescript before joining the node. (for example: keadm join --pre-run=./test-script.sh ...)")

	cmd.Flags().StringVar(&joinOptions.PostRun, common.FlagNamePostRun, joinOptions.PostRun,
		"Execute the postscript after joining the node. (for example: keadm join --post-run=./test-script.sh ...)")
}

// setOSEdgeCoreConfig applies the join options that only exist on this OS.
func setOSEdgeCoreConfig(opt *common.JoinOptions, cfg *v1alpha2.EdgeCoreConfig) error {
	switch opt.CGroupDriver {
	case v1alpha2.CGroupDriverSystemd:
		cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver = v1alpha2.CGroupDriverSystemd
	case v1alpha2.CGroupDriverCGroupFS:
		cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver = v1alpha2.CGroupDriverCGroupFS
	default:
		return fmt.Errorf("unsupported CGroupDriver: %s", opt.CGroupDriver)
	}
	return nil
}

func join(opt *common.JoinOptions, step *common.Step) error {
	step.Printf("Create the necessary directories")
	if err := createDirs(); err != nil {
		return err
	}

	// Do not create any files in the management directory,
	// you need to mount the contents of the mirror first.
	if err := pullAndCopyResources(opt, step); err != nil {
		return err
	}

	step.Printf("Generate systemd service file")
	extSystem, err := extsystem.GetExtSystem()
	if err != nil {
		return fmt.Errorf("failed to get ext system, err: %v", err)
	}
	binpath := filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName)
	if err := extSystem.ServiceCreate(constants.KubeEdgeBinaryName, binpath, nil, nil); err != nil {
		return fmt.Errorf("failed to create edgecore systemd service, err: %v", err)
	}

	// write token to bootstrap configure file
	if err := createBootstrapFile(opt); err != nil {
		return fmt.Errorf("create bootstrap file failed: %v", err)
	}
	// Delete the bootstrap file, so the credential used for TLS bootstrap is removed from disk
	defer os.Remove(constants.BootstrapFile)

	step.Printf("Generate EdgeCore default configuration")
	if err := createEdgeConfigFiles(opt, filepath.Join(constants.KubeEdgePath, "config/edgecore.yaml")); err != nil {
		return fmt.Errorf("create edge config file failed: %v", err)
	}

	step.Printf("Run EdgeCore daemon")
	if err := runEdgeCore(); err != nil {
		return fmt.Errorf("start edgecore failed: %v", err)
	}

	// wait for edgecore start successfully using specified token
	// if edgecore start, it will get ca/certs from cloud
	// if ca/certs generated, we can remove bootstrap file
	err = wait.Poll(10*time.Second, 300*time.Second, func() (bool, error) {
		if files.FileExists(edgeCoreConfig.Modules.EdgeHub.TLSCAFile) &&
			files.FileExists(edgeCoreConfig.Modules.EdgeHub.TLSCertFile) &&
			files.FileExists(edgeCoreConfig.Modules.EdgeHub.TLSPrivateKeyFile) {
			return true, nil
		}
		return false, nil
	})

	if err != nil {
		return err
	}
	step.Printf("Install Complete!")
	return err
}

func pullAndCopyResources(opt *common.JoinOptions, step *common.Step) error {
	ctx := context.Background()
	imageSet := util.EdgeSet(opt)
	images := imageSet.List()

	runtime, err := containers.NewContainerRuntime(opt.RemoteRuntimeEndpoint, opt.CGroupDriver)
	if err != nil {
		return err
	}

	step.Printf("Pull Images")
	if err := runtime.PullImages(ctx, images, nil); err != nil {
		return fmt.Errorf("pull Images failed: %v", err)
	}

	step.Printf("Copy resources from the image to the management directory")
	containerPath := filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName)
	hostPath := filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName)
	files := map[string]string{containerPath: hostPath}
	if err := runtime.CopyResources(ctx, imageSet.Get(util.EdgeCore), files); err != nil {
		return fmt.Errorf("copy resources failed: %v", err)
	}
	return nil
}

func runEdgeCore() error {
	//If selinux is enabled, it is necessary to modify the context of edgecore, as edgecore is copied from the container
	//and will be marked as container_file_t by selinux in container, the marked file cannot be operated by the host process.
	err := selinuxLabelRevision(selinux.GetEnabled())
	if err != nil {
		return err
	}
	systemdExist := util.HasSystemd()

	var binExec, tip string
	if systemdExist {
		tip = fmt.Sprintf("KubeEdge edgecore is running, For logs visit: journalctl -u %s.service -xe", common.EdgeCore)
		binExec = fmt.Sprintf(
			"sudo systemctl daemon-reload && sudo systemctl enable %s && sudo systemctl start %s",
			common.EdgeCore, common.EdgeCore)
	} else {
		logFiles := filepath.Join(constants.KubeEdgeLogPath, constants.KubeEdgeBinaryName+".log")
		tip = fmt.Sprintf("KubeEdge edgecore is running, For logs visit: %s", logFiles)
		binExec = fmt.Sprintf("%s > %s 2>&1 &",
			filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName),
			logFiles,
		)
	}

	cmd := execs.NewCommand(binExec)
	if err := cmd.Exec(); err != nil {
		return err
	}
	klog.Infoln(cmd.GetStdOut())
	klog.Infoln(tip)
	return nil
}

func selinuxLabelRevision(enable bool) error {
	if !enable {
		return nil
	}

	label, err := selinux.FileLabel(filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName))
	if err != nil {
		return fmt.Errorf("get selinux context of edgecore failed with error:%w", err)
	}

	if label != util.EdgeCoreSELinuxLabel {
		if err = selinux.SetFileLabel(filepath.Join(constants.KubeEdgeUsrBinPath, constants.KubeEdgeBinaryName),
			util.EdgeCoreSELinuxLabel); err != nil {
			return fmt.Errorf("reset selinux context on edgecore failed with error:%w", err)
		}
	}
	return nil
}
