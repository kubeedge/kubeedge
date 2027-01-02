package translator

import (
	"encoding/json"
	"fmt"

	"github.com/golang/protobuf/proto"
	"k8s.io/klog/v2"

	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/pkg/viaduct/pkg/protos/message"
)

type MessageTranslator struct {
}

func NewTran() *MessageTranslator {
	return &MessageTranslator{}
}

func (t *MessageTranslator) protoToModel(src *message.Message, dst *model.Message) error {
	if src == nil || src.Header == nil || src.Router == nil {
		return fmt.Errorf("invalid message: missing header or router")
	}

	dst.BuildHeader(src.Header.ID, src.Header.ParentID, int64(src.Header.Timestamp)).
		BuildRouter(src.Router.Source, src.Router.Group, src.Router.Resouce, src.Router.Operation).
		FillBody(src.Content)

	// TODO:
	dst.Header.Sync = src.Header.Sync

	return nil
}

func (t *MessageTranslator) modelToProto(src *model.Message, dst *message.Message) error {
	dst.Header.ID = src.GetID()
	dst.Header.ParentID = src.GetParentID()
	dst.Header.Timestamp = int64(src.GetTimestamp())
	dst.Header.Sync = src.IsSync()
	dst.Router.Source = src.GetSource()
	dst.Router.Group = src.GetGroup()
	dst.Router.Resouce = src.GetResource()
	dst.Router.Operation = src.GetOperation()
	if content := src.GetContent(); content != nil {
		switch content := content.(type) {
		case []byte:
			dst.Content = content
		case string:
			dst.Content = []byte(content)
		default:
			bytes, err := json.Marshal(content)
			if err != nil {
				klog.Error("failed to marshal")
				return err
			}
			dst.Content = bytes
		}
	}
	return nil
}

func (t *MessageTranslator) Decode(raw []byte, msg interface{}) error {
	modelMessage, ok := msg.(*model.Message)
	if !ok || modelMessage == nil {
		return fmt.Errorf("bad msg type")
	}

	protoMessage := message.Message{}
	err := proto.Unmarshal(raw, &protoMessage)
	if err != nil {
		klog.Error("failed to unmarshal payload")
		return err
	}
	return t.protoToModel(&protoMessage, modelMessage)
}

func (t *MessageTranslator) Encode(msg interface{}) ([]byte, error) {
	modelMessage, ok := msg.(*model.Message)
	if !ok || modelMessage == nil {
		return nil, fmt.Errorf("bad msg type")
	}

	protoMessage := message.Message{
		Header: &message.MessageHeader{},
		Router: &message.MessageRouter{},
	}

	err := t.modelToProto(modelMessage, &protoMessage)
	if err != nil {
		klog.Error("failed to copy message")
		return nil, err
	}

	msgBytes, err := proto.Marshal(&protoMessage)
	if err != nil {
		klog.Error("failed to marshal message")
		return nil, err
	}

	return msgBytes, nil
}
