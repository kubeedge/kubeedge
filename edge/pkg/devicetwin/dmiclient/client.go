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

package dmiclient

import (
	"fmt"
	"net"
	"sync"
	"time"

	"golang.org/x/net/context"
	"google.golang.org/grpc"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/devices/v1beta1"
	dmiapi "github.com/kubeedge/api/apis/dmi/v1beta1"
	deviceconst "github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/constants"
	"github.com/kubeedge/kubeedge/edge/pkg/devicetwin/dtcommon"
)

type DMIClient struct {
	protocol   string
	socket     string
	Client     dmiapi.DeviceMapperServiceClient
	Ctx        context.Context
	Conn       *grpc.ClientConn
	CancelFunc context.CancelFunc
}

type DMIClients struct {
	mutex   sync.Mutex
	clients map[string]*DMIClient
}

var DMIClientsImp *DMIClients

func init() {
	DMIClientsImp = &DMIClients{
		mutex:   sync.Mutex{},
		clients: make(map[string]*DMIClient),
	}
}

func (dc *DMIClient) connect() error {
	dialer := func(addr string, t time.Duration) (net.Conn, error) {
		return net.Dial(deviceconst.UnixNetworkType, addr)
	}

	conn, err := grpc.Dial(dc.socket, grpc.WithInsecure(), grpc.WithDialer(dialer))
	if err != nil {
		klog.Errorf("did not connect: %v\n", err)
		return err
	}

	c := dmiapi.NewMapperClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

	dc.Client = c
	dc.Ctx = ctx
	dc.Conn = conn
	dc.CancelFunc = cancel

	return nil
}

func (dc *DMIClient) close() {
	if dc.Conn != nil {
		dc.Conn.Close()
	}
	if dc.CancelFunc != nil {
		dc.CancelFunc()
	}
	dc.Client = nil
}

func createDeviceRequest(device *v1beta1.Device) (*dmiapi.RegisterDeviceRequest, error) {
	d, err := dtcommon.ConvertDevice(device)
	if err != nil {
		return nil, err
	}

	return &dmiapi.RegisterDeviceRequest{
		Device: d,
	}, nil
}

func removeDeviceRequest(device *v1beta1.Device) (*dmiapi.RemoveDeviceRequest, error) {
	return &dmiapi.RemoveDeviceRequest{
		DeviceName:      device.Name,
		DeviceNamespace: device.Namespace,
	}, nil
}

func updateDeviceRequest(device *v1beta1.Device) (*dmiapi.UpdateDeviceRequest, error) {
	d, err := dtcommon.ConvertDevice(device)
	if err != nil {
		return nil, err
	}

	return &dmiapi.UpdateDeviceRequest{
		Device: d,
	}, nil
}

func createDeviceModelRequest(model *v1beta1.DeviceModel) (*dmiapi.CreateDeviceModelRequest, error) {
	m, err := dtcommon.ConvertDeviceModel(model)
	if err != nil {
		return nil, err
	}

	return &dmiapi.CreateDeviceModelRequest{
		Model: m,
	}, nil
}

func updateDeviceModelRequest(model *v1beta1.DeviceModel) (*dmiapi.UpdateDeviceModelRequest, error) {
	m, err := dtcommon.ConvertDeviceModel(model)
	if err != nil {
		return nil, err
	}

	return &dmiapi.UpdateDeviceModelRequest{
		Model: m,
	}, nil
}

func removeDeviceModelRequest(deviceModel *v1beta1.DeviceModel) (*dmiapi.RemoveDeviceModelRequest, error) {
	return &dmiapi.RemoveDeviceModelRequest{
		ModelName:      deviceModel.Name,
		ModelNamespace: deviceModel.Namespace,
	}, nil
}

func (dcs *DMIClients) getDMIClientByProtocol(protocol string) (*DMIClient, error) {
	dcs.mutex.Lock()
	defer dcs.mutex.Unlock()
	dc, ok := dcs.clients[protocol]
	if !ok {
		return nil, fmt.Errorf("fail to get dmi client of protocol %s", protocol)
	}
	return dc, nil
}

// If the DMIClient for this protocol does not exist and tryConnect is false, then only the corresponding
// DMIClient will be created; otherwise, an attempt will be made to connect to the sockPath.
// If a connection to the given sockPath cannot be established (e.g., the mapper app is not running), it indicates
// that the mapper corresponding to the sockPath does not need to be re-registered; otherwise, the DMIClient for
// that protocol will be created normally.
func (dcs *DMIClients) CreateDMIClient(protocol, sockPath string, tryConnect bool) error {
	dcs.mutex.Lock()
	if dc, ok := dcs.clients[protocol]; ok {
		dc.protocol = protocol
		dc.socket = sockPath
		dcs.mutex.Unlock()
		return nil
	}
	dcs.mutex.Unlock()

	dc := &DMIClient{
		protocol: protocol,
		socket:   sockPath,
	}
	if tryConnect {
		defer dc.close()
		if err := dc.connect(); err != nil {
			return fmt.Errorf("fail to connect the mapper app for protocol %s with socket %s: %v", protocol, sockPath, err)
		}
	}
	dcs.mutex.Lock()
	defer dcs.mutex.Unlock()
	if existing, ok := dcs.clients[protocol]; ok {
		existing.protocol = protocol
		existing.socket = sockPath
		return nil
	}
	dcs.clients[protocol] = dc
	klog.V(3).Infof("created dmi client for protocol %s with socket %s successfully", protocol, sockPath)
	return nil
}

func (dcs *DMIClients) getDMIClientConn(protocol string) (*DMIClient, error) {
	dcs.mutex.Lock()
	registered, ok := dcs.clients[protocol]
	if !ok {
		dcs.mutex.Unlock()
		return nil, fmt.Errorf("fail to get dmi client of protocol %s", protocol)
	}
	// Snapshot protocol/socket into a per-call client so concurrent RPCs and
	// CreateDMIClient socket updates do not race on shared Conn/Client/Ctx fields.
	dc := &DMIClient{
		protocol: registered.protocol,
		socket:   registered.socket,
	}
	dcs.mutex.Unlock()

	if err := dc.connect(); err != nil {
		return nil, err
	}
	return dc, nil
}

func (dcs *DMIClients) RegisterDevice(device *v1beta1.Device) error {
	protocol := device.Spec.Protocol.ProtocolName

	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	cdr, err := createDeviceRequest(device)
	if err != nil {
		return fmt.Errorf("fail to create createDeviceRequest for device %s with err: %v", device.Name, err)
	}
	_, err = dc.Client.RegisterDevice(dc.Ctx, cdr)
	if err != nil {
		return err
	}
	return nil
}

func (dcs *DMIClients) RemoveDevice(device *v1beta1.Device) error {
	protocol := device.Spec.Protocol.ProtocolName

	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	rdr, err := removeDeviceRequest(device)
	if err != nil {
		return fmt.Errorf("fail to generate RemoveDeviceRequest for device %s with err: %v", device.Name, err)
	}
	_, err = dc.Client.RemoveDevice(dc.Ctx, rdr)
	if err != nil {
		return err
	}
	return nil
}

func (dcs *DMIClients) UpdateDevice(device *v1beta1.Device) error {
	protocol := device.Spec.Protocol.ProtocolName

	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	udr, err := updateDeviceRequest(device)
	if err != nil {
		return fmt.Errorf("fail to generate UpdateDeviceRequest for device %s with err: %v", device.Name, err)
	}
	_, err = dc.Client.UpdateDevice(dc.Ctx, udr)
	if err != nil {
		return err
	}
	return nil
}

func (dcs *DMIClients) CreateDeviceModel(model *v1beta1.DeviceModel) error {
	protocol := model.Spec.Protocol
	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	cdmr, err := createDeviceModelRequest(model)
	if err != nil {
		return fmt.Errorf("fail to create RegisterDeviceModelRequest for device model %s with err: %v", model.Name, err)
	}
	_, err = dc.Client.CreateDeviceModel(dc.Ctx, cdmr)
	if err != nil {
		return err
	}
	return nil
}

func (dcs *DMIClients) RemoveDeviceModel(model *v1beta1.DeviceModel) error {
	protocol := model.Spec.Protocol
	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	rdmr, err := removeDeviceModelRequest(model)
	if err != nil {
		return fmt.Errorf("fail to create RemoveDeviceModelRequest for device model %s with err: %v", model.Name, err)
	}
	_, err = dc.Client.RemoveDeviceModel(dc.Ctx, rdmr)
	if err != nil {
		return err
	}
	return nil
}

func (dcs *DMIClients) UpdateDeviceModel(model *v1beta1.DeviceModel) error {
	protocol := model.Spec.Protocol
	dc, err := dcs.getDMIClientConn(protocol)
	if err != nil {
		return err
	}

	defer dc.close()

	udmr, err := updateDeviceModelRequest(model)
	if err != nil {
		return fmt.Errorf("fail to create UpdateDeviceModelRequest for device model %s with err: %v", model.Name, err)
	}
	_, err = dc.Client.UpdateDeviceModel(dc.Ctx, udmr)
	if err != nil {
		return err
	}
	return nil
}
