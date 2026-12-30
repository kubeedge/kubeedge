package client

import (
	"encoding/json"
	"errors"
	"fmt"

	api "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
)

// SecretsGetter is interface to get client secrets
type SecretsGetter interface {
	Secrets(namespace string) SecretsInterface
}

// SecretsInterface is interface for client secret
type SecretsInterface interface {
	Create(*api.Secret) (*api.Secret, error)
	Update(*api.Secret) error
	Delete(name string) error
	Get(name string) (*api.Secret, error)
}

type secrets struct {
	namespace   string
	send        SendInterface
	metaService MetaServiceInterface
}

func newSecrets(namespace string, s SendInterface) *secrets {
	return &secrets{
		send:        s,
		namespace:   namespace,
		metaService: dbclient.NewMetaService(),
	}
}

func (c *secrets) Create(*api.Secret) (*api.Secret, error) {
	return nil, nil
}

func (c *secrets) Update(*api.Secret) error {
	return nil
}

func (c *secrets) Delete(string) error {
	return nil
}

func (c *secrets) Get(name string) (*api.Secret, error) {
	resource := fmt.Sprintf("%s/%s/%s", c.namespace, model.ResourceTypeSecret, name)
	secretMsg := message.BuildMsg(modules.MetaGroup, "", modules.EdgedModuleName, resource, model.QueryOperation, nil)
	remoteGet := func() (*api.Secret, error) {
		msg, err := c.send.SendSync(secretMsg)
		if err != nil {
			return nil, fmt.Errorf("get secret from metaManager failed, err: %v", err)
		}
		content, err := msg.GetContentData()
		if err != nil {
			return nil, fmt.Errorf("parse message to secret failed, err: %v", err)
		}
		// Offline, metamanager replies with the edge DB rows; with none, decode as before.
		if msg.GetOperation() == model.ResponseOperation && msg.GetSource() == modules.MetaManagerModuleName {
			var lists []string
			if json.Unmarshal(content, &lists) == nil && len(lists) > 0 {
				return handleSecretFromMetaDB(&lists)
			}
		}
		return handleSecretFromMetaManager(content)
	}

	metas, err := c.metaService.QueryMeta("key", resource)
	if err != nil || len(*metas) == 0 {
		return remoteGet()
	}
	secret, err := handleSecretFromMetaDB(metas)
	var statusErr *apierrors.StatusError
	if !errors.As(err, &statusErr) || !connect.IsConnected() {
		return secret, err
	}
	secret, remoteErr := remoteGet()
	if remoteErr != nil && !errors.As(remoteErr, &statusErr) {
		// The cloud could not answer, so keep its last answer.
		return nil, err
	}
	return secret, remoteErr
}

func handleSecretFromMetaDB(lists *[]string) (*api.Secret, error) {
	if len(*lists) != 1 {
		return nil, fmt.Errorf("secret length from meta db is %d", len(*lists))
	}

	if err := statusErrorFrom([]byte((*lists)[0])); err != nil {
		return nil, err
	}
	var secret api.Secret
	err := json.Unmarshal([]byte((*lists)[0]), &secret)
	if err != nil {
		return nil, fmt.Errorf("unmarshal message to secret from db failed, err: %v", err)
	}
	return &secret, nil
}

func handleSecretFromMetaManager(content []byte) (*api.Secret, error) {
	if err := statusErrorFrom(content); err != nil {
		return nil, err
	}
	var secret api.Secret
	err := json.Unmarshal(content, &secret)
	if err != nil {
		return nil, fmt.Errorf("unmarshal message to secret failed, err: %v", err)
	}
	return &secret, nil
}
