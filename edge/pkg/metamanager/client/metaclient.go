package client

import (
	"encoding/json"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"

	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

var (
	syncPeriod         = 10 * time.Millisecond
	syncMsgRespTimeout = 1 * time.Minute
)

// CoreInterface is interface of metaclient
type CoreInterface interface {
	PodsGetter
	PodStatusGetter
	ConfigMapsGetter
	EventsGetter
	NodesGetter
	NodeStatusGetter
	SecretsGetter
	ServiceAccountTokenGetter
	ServiceAccountsGetter
	PersistentVolumesGetter
	PersistentVolumeClaimsGetter
	VolumeAttachmentsGetter
	LeasesGetter
	CertificateSigningRequestsGetter
}

type metaClient struct {
	send SendInterface
}

func (m *metaClient) Pods(namespace string) PodsInterface {
	return newPods(namespace, m.send)
}

func (m *metaClient) ConfigMaps(namespace string) ConfigMapsInterface {
	return newConfigMaps(namespace, m.send)
}

func (m *metaClient) Events(namespace string) EventsInterface {
	return newEvents(namespace, m.send)
}

func (m *metaClient) Nodes(namespace string) NodesInterface {
	return newNodes(namespace, m.send)
}

func (m *metaClient) NodeStatus(namespace string) NodeStatusInterface {
	return newNodeStatus(namespace, m.send)
}

func (m *metaClient) Secrets(namespace string) SecretsInterface {
	return newSecrets(namespace, m.send)
}

func (m *metaClient) ServiceAccountToken() ServiceAccountTokenInterface {
	return newServiceAccountToken(m.send)
}

func (m *metaClient) ServiceAccounts(namespace string) ServiceAccountInterface {
	return newServiceAccount(namespace)
}

func (m *metaClient) PodStatus(namespace string) PodStatusInterface {
	return newPodStatus(namespace, m.send)
}

// New PersistentVolumes metaClient
func (m *metaClient) PersistentVolumes() PersistentVolumesInterface {
	return newPersistentVolumes(m.send)
}

// New PersistentVolumeClaims metaClient
func (m *metaClient) PersistentVolumeClaims(namespace string) PersistentVolumeClaimsInterface {
	return newPersistentVolumeClaims(namespace, m.send)
}

// New VolumeAttachments metaClient
func (m *metaClient) VolumeAttachments(namespace string) VolumeAttachmentsInterface {
	return newVolumeAttachments(namespace, m.send)
}

func (m *metaClient) Leases(namespace string) LeasesInterface {
	return newLeases(namespace, m.send)
}

func (m *metaClient) CertificateSigningRequests() CertificateSigningRequestInterface {
	return newCertificateSigningRequests(m.send)
}

// New creates new metaclient
func New() CoreInterface {
	return &metaClient{
		send: newSend(),
	}
}

// SendInterface is to sync interface
type SendInterface interface {
	SendSync(message *model.Message) (*model.Message, error)
	Send(message *model.Message)
}

type send struct {
}

func newSend() SendInterface {
	return &send{}
}

func (s *send) SendSync(message *model.Message) (*model.Message, error) {
	var err error
	var resp model.Message
	retries := 0
	err = wait.Poll(syncPeriod, syncMsgRespTimeout, func() (bool, error) {
		resp, err = beehiveContext.SendSync(modules.MetaManagerModuleName, *message, syncMsgRespTimeout)
		retries++
		if err == nil {
			klog.V(4).Infof("send sync message %s succeed and response: %v", message.GetResource(), resp)
			return true, nil
		}
		if retries < 3 {
			klog.Errorf("send sync message %s failed, error:%v, retries: %d", message.GetResource(), err, retries)
			return false, nil
		}
		return true, err
	})
	return &resp, err
}

func (s *send) Send(message *model.Message) {
	beehiveContext.Send(modules.MetaManagerModuleName, *message)
}

// MetaServiceInterface is interface for meta service operations
type MetaServiceInterface interface {
	InsertOrUpdate(meta *models.Meta) error
	QueryMeta(key, value string) (*[]string, error)
}

// statusErrorFrom returns the API error that the cloud sent in place of an object, if data holds one.
func statusErrorFrom(data []byte) error {
	var statusErr apierrors.StatusError
	if json.Unmarshal(data, &statusErr) == nil && statusErr.ErrStatus.Status == metav1.StatusFailure {
		return &statusErr
	}
	return nil
}
