package servicebus

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kubeedge/beehive/pkg/core/model"
)

type recordingTarget struct {
	calls int
}

func (*recordingTarget) Name() string { return "test" }

func (t *recordingTarget) GoToTarget(map[string]interface{}, chan struct{}) (interface{}, error) {
	t.calls++
	return nil, nil
}

func TestForwardContentError(t *testing.T) {
	target := &recordingTarget{}
	msg := model.NewMessage("").FillBody(make(chan int))

	_, err := (&ServiceBus{}).Forward(target, msg)
	assert.Error(t, err)
	assert.Zero(t, target.calls)
}
