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

package eventbus

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	MQTT "github.com/eclipse/paho.mqtt.golang"
	"github.com/stretchr/testify/assert"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	eventconfig "github.com/kubeedge/kubeedge/edge/pkg/eventbus/config"
	mqttBus "github.com/kubeedge/kubeedge/edge/pkg/eventbus/mqtt"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
)

// TestMain initializes the database once for the package, because dao.Init
// only opens the database on the first call.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "eventbus-test")
	if err != nil {
		panic(err)
	}
	dao.Init(filepath.Join(dir, "edgecore.db"), &v1alpha2.EventBus{Enable: true})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// exitCode is the value the patched os.Exit panics with.
type exitCode int

// TestStartExitsWhenExternalMqttClientFails checks that Start exits with status 1
// when the clients of the external MQTT broker cannot be created, for example
// because the eventBus TLS files cannot be loaded.
func TestStartExitsWhenExternalMqttClientFails(t *testing.T) {
	origMode := eventconfig.Config.MqttMode
	origHub := mqttBus.MQTTHub
	defer func() {
		eventconfig.Config.MqttMode = origMode
		mqttBus.MQTTHub = origHub
	}()
	eventconfig.Config.MqttMode = v1alpha2.MqttModeExternal

	patchRegister := gomonkey.ApplyFunc(mqttBus.RegisterMsgHandler, func() {})
	defer patchRegister.Reset()
	patchExit := gomonkey.ApplyFunc(os.Exit, func(code int) { panic(exitCode(code)) })
	defer patchExit.Reset()
	// If Start did not exit, it would go on to block in pubCloudMsgToEdge.
	patchPubCloudMsg := gomonkey.ApplyPrivateMethod(reflect.TypeOf(&eventbus{}), "pubCloudMsgToEdge",
		func(_ *eventbus) { panic("Start went on after the init error") })
	defer patchPubCloudMsg.Reset()

	hubType := reflect.TypeOf(&mqttBus.Client{})
	tests := []struct {
		name   string
		subErr error
		pubErr error
	}{
		{name: "sub client fails", subErr: errors.New("sub failed")},
		{name: "pub client fails", pubErr: errors.New("pub failed")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			patchSub := gomonkey.ApplyMethod(hubType, "InitSubClient",
				func(_ *mqttBus.Client) error { return tt.subErr })
			defer patchSub.Reset()
			patchPub := gomonkey.ApplyMethod(hubType, "InitPubClient",
				func(_ *mqttBus.Client) error { return tt.pubErr })
			defer patchPub.Reset()

			assert.PanicsWithValue(t, exitCode(1), func() { (&eventbus{}).Start() })
		})
	}
}

// refusingClient is a connected MQTT client whose broker refuses every subscribe.
type refusingClient struct{ MQTT.Client }

func (refusingClient) IsConnected() bool { return true }

func (refusingClient) Subscribe(string, byte, MQTT.MessageHandler) MQTT.Token {
	return failedToken{}
}

type failedToken struct{ MQTT.Token }

func (failedToken) Wait() bool { return true }

func (failedToken) Error() error { return errors.New("subscribe refused") }

// TestStoredTopics checks which topics are stored after a subscribe or an
// unsubscribe message from the cloud. The cloud sends each message only once,
// and after a reconnect the eventbus subscribes only to the stored topics.
func TestStoredTopics(t *testing.T) {
	origMode := eventconfig.Config.MqttMode
	origHub := mqttBus.MQTTHub
	defer func() {
		eventconfig.Config.MqttMode = origMode
		mqttBus.MQTTHub = origHub
	}()
	eventconfig.Config.MqttMode = v1alpha2.MqttModeExternal

	eb := newEventbus(true)
	notConnected := MQTT.NewClient(MQTT.NewClientOptions())

	tests := []struct {
		name   string
		client MQTT.Client
		stored bool
		handle func(topic string)
		topic  string
		want   bool
	}{
		{name: "subscribe while not connected", client: notConnected, handle: eb.subscribe, topic: "default/new", want: true},
		{name: "subscribe to a malformed topic while not connected", client: notConnected, handle: eb.subscribe, topic: "default/b#"},
		{name: "subscribe to a topic with a control character while not connected", client: notConnected, handle: eb.subscribe, topic: "default/b\n"},
		{name: "subscribe to a topic with too many levels while not connected", client: notConnected, handle: eb.subscribe, topic: "default" + strings.Repeat("/a", 200)},
		{name: "subscribe to a topic with a slash after # while not connected", client: notConnected, handle: eb.subscribe, topic: "default/#/"},
		{name: "subscribe to a topic with a noncharacter while not connected", client: notConnected, handle: eb.subscribe, topic: "default/\uffff"},
		{name: "subscribe to a topic that is too long while not connected", client: notConnected, handle: eb.subscribe, topic: strings.Repeat("a", 65536)},
		{name: "subscribe to $share while not connected", client: notConnected, handle: eb.subscribe, topic: "$share"},
		{name: "subscribe refused by the broker", client: refusingClient{}, handle: eb.subscribe, topic: "default/refused"},
		{name: "unsubscribe while not connected", client: notConnected, stored: true, handle: eb.unsubscribe, topic: "default/old"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mqttBus.MQTTHub = &mqttBus.Client{SubCli: tt.client}
			defer func() { assert.NoError(t, eb.ebs.DeleteTopicsByKey(tt.topic)) }()
			if tt.stored {
				assert.NoError(t, eb.ebs.InsertTopics(tt.topic))
			}

			tt.handle(tt.topic)

			var topics []string
			// QueryAllTopics returns an error when no topic is stored.
			if stored, err := eb.ebs.QueryAllTopics(); err == nil {
				topics = *stored
			}
			assert.Equal(t, tt.want, slices.Contains(topics, tt.topic), "stored topics: %v", topics)
		})
	}
}

// recordingClient is an MQTT client that is not connected and records the requests.
type recordingClient struct {
	MQTT.Client
	calls []string
}

func (*recordingClient) IsConnected() bool { return false }

func (c *recordingClient) Subscribe(topic string, _ byte, _ MQTT.MessageHandler) MQTT.Token {
	c.calls = append(c.calls, "subscribe "+topic)
	return failedToken{}
}

func (c *recordingClient) Unsubscribe(topics ...string) MQTT.Token {
	c.calls = append(c.calls, "unsubscribe "+topics[0])
	return failedToken{}
}

// TestStoreError checks that the request still goes to the client when the
// topic store returns an error.
func TestStoreError(t *testing.T) {
	origMode := eventconfig.Config.MqttMode
	origHub := mqttBus.MQTTHub
	defer func() {
		eventconfig.Config.MqttMode = origMode
		mqttBus.MQTTHub = origHub
	}()
	eventconfig.Config.MqttMode = v1alpha2.MqttModeExternal
	client := &recordingClient{}
	mqttBus.MQTTHub = &mqttBus.Client{SubCli: client}

	eb := newEventbus(true)
	patches := gomonkey.ApplyMethodReturn(eb.ebs, "InsertTopics", errors.New("disk full"))
	defer patches.Reset()
	patches.ApplyMethodReturn(eb.ebs, "DeleteTopicsByKey", errors.New("disk full"))

	eb.subscribe("default/a")
	eb.unsubscribe("default/a")

	assert.Equal(t, []string{"subscribe default/a", "unsubscribe default/a"}, client.calls)
}
