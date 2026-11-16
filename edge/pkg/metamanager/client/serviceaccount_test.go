/*
Copyright 2025 The KubeEdge Authors.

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

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

type fakeSend struct {
	syncHandler func(*model.Message) (*model.Message, error)
	sendHandler func(*model.Message)
}

func (f *fakeSend) SendSync(message *model.Message) (*model.Message, error) {
	if f.syncHandler != nil {
		return f.syncHandler(message)
	}
	return &model.Message{}, nil
}

func (f *fakeSend) Send(message *model.Message) {
	if f.sendHandler != nil {
		f.sendHandler(message)
	}
}

func newFakeSend() *fakeSend {
	return &fakeSend{}
}

func TestNewServiceAccountToken(t *testing.T) {
	assert := assert.New(t)

	sendInterface := newFakeSend()

	sat := newServiceAccountToken(sendInterface)
	assert.NotNil(sat)
	assert.NotNil(sat.send)
	assert.Equal(sendInterface, sat.send)
}

func TestRequiresRefresh(t *testing.T) {
	assert := assert.New(t)

	now := time.Now()
	testcases := []struct {
		name     string
		tr       *authenticationv1.TokenRequest
		expected bool
	}{
		{
			name: "Not expired",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
				},
				Status: authenticationv1.TokenRequestStatus{
					ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour)),
				},
			},
			expected: false,
		},
		{
			name: "Expired",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
				},
				Status: authenticationv1.TokenRequestStatus{
					ExpirationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
				},
			},
			expected: true,
		},
		{
			name: "Near expiration (within 20% of TTL)",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
				},
				Status: authenticationv1.TokenRequestStatus{
					ExpirationTimestamp: metav1.NewTime(now.Add(time.Minute * 10)),
				},
			},
			expected: true,
		},
		{
			name: "Beyond max TTL",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					ExpirationSeconds: func() *int64 { i := int64(24 * 3600 * 2); return &i }(),
				},
				Status: authenticationv1.TokenRequestStatus{
					ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour * 48)),
					Token:               "test-token",
				},
			},
			expected: false,
		},
		{
			name: "Nil ExpirationSeconds",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					ExpirationSeconds: nil,
				},
				Status: authenticationv1.TokenRequestStatus{
					ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour)),
				},
			},
			expected: false,
		},
	}

	for _, test := range testcases {
		t.Run(test.name, func(t *testing.T) {
			result := requiresRefresh(test.tr)
			assert.Equal(test.expected, result)
		})
	}
}

func TestKeyFunc(t *testing.T) {
	assert := assert.New(t)

	testcases := []struct {
		name      string
		saName    string
		namespace string
		tr        *authenticationv1.TokenRequest
		expected  string
	}{
		{
			// Zero ExpirationTimestamp: defensive fallback returns base key only.
			name:      "Basic TokenRequest",
			saName:    "test-sa",
			namespace: "default",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					Audiences:         []string{"audience1", "audience2"},
					ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
					BoundObjectRef: &authenticationv1.BoundObjectReference{
						Kind: "Pod",
						Name: "test-pod",
						UID:  "12345",
					},
				},
			},
			expected: `"test-sa"/"default"/[]string{"audience1", "audience2"}/3600/v1.BoundObjectReference{Kind:"Pod", APIVersion:"", Name:"test-pod", UID:"12345"}`,
		},
		{
			name:      "TokenRequest with nil ExpirationSeconds",
			saName:    "test-sa",
			namespace: "kube-system",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{
					Audiences:         []string{"audience3"},
					ExpirationSeconds: nil,
					BoundObjectRef:    nil,
				},
			},
			expected: `"test-sa"/"kube-system"/[]string{"audience3"}/0/v1.BoundObjectReference{Kind:"", APIVersion:"", Name:"", UID:""}`,
		},
		{
			name:      "TokenRequest with empty fields",
			saName:    "test-sa",
			namespace: "default",
			tr: &authenticationv1.TokenRequest{
				Spec: authenticationv1.TokenRequestSpec{},
			},
			expected: `"test-sa"/"default"/[]string(nil)/0/v1.BoundObjectReference{Kind:"", APIVersion:"", Name:"", UID:""}`,
		},
	}

	for _, test := range testcases {
		t.Run(test.name, func(t *testing.T) {
			result := KeyFunc(test.saName, test.namespace, test.tr)
			assert.Equal(test.expected, result)
		})
	}

	// Non-zero ExpirationTimestamp: key is suffixed with UnixNano of the expiry.
	t.Run("per-generation key with ExpirationTimestamp", func(t *testing.T) {
		fixedTime := time.Unix(1700000000, 0)
		tr := &authenticationv1.TokenRequest{
			Spec: authenticationv1.TokenRequestSpec{
				Audiences:         []string{"aud"},
				ExpirationSeconds: func() *int64 { i := int64(600); return &i }(),
			},
			Status: authenticationv1.TokenRequestStatus{
				ExpirationTimestamp: metav1.NewTime(fixedTime),
			},
		}
		base := `"my-sa"/"ns"/[]string{"aud"}/600/v1.BoundObjectReference{Kind:"", APIVersion:"", Name:"", UID:""}`
		expected := fmt.Sprintf("%s/%d", base, fixedTime.UnixNano())
		assert.Equal(expected, KeyFunc("my-sa", "ns", tr))

		// Two calls with the same timestamp must produce identical keys.
		assert.Equal(KeyFunc("my-sa", "ns", tr), KeyFunc("my-sa", "ns", tr))

		// A different expiry timestamp must produce a different key.
		tr2 := tr.DeepCopy()
		tr2.Status.ExpirationTimestamp = metav1.NewTime(fixedTime.Add(time.Hour))
		assert.NotEqual(KeyFunc("my-sa", "ns", tr), KeyFunc("my-sa", "ns", tr2))
	})
}

func TestHandleServiceAccountTokenFromMetaDB(t *testing.T) {
	assert := assert.New(t)

	validTokenRequest := &authenticationv1.TokenRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-token-request",
		},
		Spec: authenticationv1.TokenRequestSpec{
			Audiences: []string{"audience1", "audience2"},
		},
		Status: authenticationv1.TokenRequestStatus{
			Token: "test-token",
		},
	}
	tokenRequestJSON, err := json.Marshal(validTokenRequest)
	if err != nil {
		t.Fatalf("Failed to marshal valid token request: %v", err)
	}
	validContent, err := json.Marshal([]string{string(tokenRequestJSON)})
	if err != nil {
		t.Fatalf("Failed to marshal valid content: %v", err)
	}

	tokenRequest, err := handleServiceAccountTokenFromMetaDB(validContent)
	assert.NoError(err)
	assert.NotNil(tokenRequest)
	assert.Equal(validTokenRequest.Name, tokenRequest.Name)
	assert.Equal(validTokenRequest.Spec.Audiences, tokenRequest.Spec.Audiences)
	assert.Equal(validTokenRequest.Status.Token, tokenRequest.Status.Token)

	invalidContent := []byte("invalid json")
	tokenRequest, err = handleServiceAccountTokenFromMetaDB(invalidContent)
	assert.Error(err)
	assert.Nil(tokenRequest)
	assert.Contains(err.Error(), "unmarshal message to serviceaccount list from db failed")

	emptyContent, err := json.Marshal([]string{})
	if err != nil {
		t.Fatalf("Failed to marshal empty content: %v", err)
	}
	tokenRequest, err = handleServiceAccountTokenFromMetaDB(emptyContent)
	assert.Error(err)
	assert.Nil(tokenRequest)
	assert.Contains(err.Error(), "serviceaccount length from meta db is 0")

	multipleContent, err := json.Marshal([]string{"{}", "{}"})
	if err != nil {
		t.Fatalf("Failed to marshal multiple content: %v", err)
	}
	tokenRequest, err = handleServiceAccountTokenFromMetaDB(multipleContent)
	assert.Error(err)
	assert.Nil(tokenRequest)
	assert.Contains(err.Error(), "serviceaccount length from meta db is 2")

	emptyTokenContent, err := json.Marshal([]string{"{}"})
	if err != nil {
		t.Fatalf("Failed to marshal empty token content: %v", err)
	}
	tokenRequest, err = handleServiceAccountTokenFromMetaDB(emptyTokenContent)
	assert.ErrorContains(err, "serviceaccount token from meta db is empty")
	assert.Nil(tokenRequest)

	invalidTokenRequestContent, err := json.Marshal([]string{"{invalid json}"})
	if err != nil {
		t.Fatalf("Failed to marshal invalid token request content: %v", err)
	}
	tokenRequest, err = handleServiceAccountTokenFromMetaDB(invalidTokenRequestContent)
	assert.Error(err)
	assert.Nil(tokenRequest)
	assert.Contains(err.Error(), "unmarshal message to serviceaccount token from db failed")
}

func TestHandleServiceAccountTokenFromMetaManager(t *testing.T) {
	assert := assert.New(t)

	validTokenRequest := &authenticationv1.TokenRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-token-request",
		},
		Spec: authenticationv1.TokenRequestSpec{
			Audiences: []string{"audience1", "audience2"},
		},
		Status: authenticationv1.TokenRequestStatus{
			Token: "test-token",
		},
	}

	validContent, err := json.Marshal(validTokenRequest)
	if err != nil {
		t.Fatalf("Failed to marshal valid token request: %v", err)
	}

	tokenRequest, err := handleServiceAccountTokenFromMetaManager(validContent)
	assert.NoError(err)
	assert.NotNil(tokenRequest)
	assert.Equal(validTokenRequest.Name, tokenRequest.Name)
	assert.Equal(validTokenRequest.Spec.Audiences, tokenRequest.Spec.Audiences)
	assert.Equal(validTokenRequest.Status.Token, tokenRequest.Status.Token)

	invalidContent := []byte("invalid json")
	tokenRequest, err = handleServiceAccountTokenFromMetaManager(invalidContent)
	assert.Error(err)
	assert.Nil(tokenRequest)
	assert.Contains(err.Error(), "unmarshal message to service account failed")

	emptyContent := []byte("{}")
	tokenRequest, err = handleServiceAccountTokenFromMetaManager(emptyContent)
	assert.ErrorContains(err, "service account token from the cloud is empty")
	assert.Nil(tokenRequest)
}

func TestHandleServiceAccountToken_NotFound(t *testing.T) {
	notFound, err := json.Marshal(apierrors.NewNotFound(corev1.Resource("serviceaccounts"), "test-sa"))
	assert.NoError(t, err)

	result, err := handleServiceAccountTokenFromMetaManager(notFound)
	assert.Nil(t, result)
	assert.True(t, apierrors.IsNotFound(err))

	list, err := json.Marshal([]string{string(notFound)})
	assert.NoError(t, err)
	result, err = handleServiceAccountTokenFromMetaDB(list)
	assert.Nil(t, result)
	assert.EqualError(t, err, "serviceaccount token from meta db is empty")
}

func TestNewServiceAccount(t *testing.T) {
	namespace := testNamespace

	sa := newServiceAccount(namespace)

	assert.NotNil(t, sa)
	assert.IsType(t, &serviceAccount{}, sa)
	assert.Equal(t, namespace, sa.namespace)
}

func TestDeleteServiceAccountToken(t *testing.T) {
	assert := assert.New(t)

	podUID := types.UID("pod-123")

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	metaList := []models.Meta{
		{
			Key: "key1",
			Value: func() string {
				tr := authenticationv1.TokenRequest{
					Spec: authenticationv1.TokenRequestSpec{
						BoundObjectRef: &authenticationv1.BoundObjectReference{
							UID: podUID,
						},
					},
				}
				data, err := json.Marshal(tr)
				if err != nil {
					t.Fatalf("Failed to marshal token request 1: %v", err)
				}
				return string(data)
			}(),
		},
		{
			Key: "key2",
			Value: func() string {
				tr := authenticationv1.TokenRequest{
					Spec: authenticationv1.TokenRequestSpec{
						BoundObjectRef: &authenticationv1.BoundObjectReference{
							UID: "other-pod",
						},
					},
				}
				data, err := json.Marshal(tr)
				if err != nil {
					t.Fatalf("Failed to marshal token request 2: %v", err)
				}
				return string(data)
			}(),
		},
	}

	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(key, value string) (*[]models.Meta, error) {
			assert.Equal("type", key)
			assert.Equal(model.ResourceTypeServiceAccountToken, value)
			return &metaList, nil
		})

	var deletedKey string
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(key string) error {
			deletedKey = key
			return nil
		})

	sat := &serviceAccountToken{}
	sat.DeleteServiceAccountToken(podUID)
	assert.Equal("key1", deletedKey)

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(key, value string) (*[]models.Meta, error) {
			return nil, errors.New("query meta error")
		})
	sat.DeleteServiceAccountToken(podUID)

	patches.Reset()
	metaList = []models.Meta{{Key: "key1", Value: "invalid json"}}
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(key, value string) (*[]models.Meta, error) {
			return &metaList, nil
		})
	sat.DeleteServiceAccountToken(podUID)

	patches.Reset()
	metaList = []models.Meta{
		{
			Key: "key1",
			Value: func() string {
				tr := authenticationv1.TokenRequest{
					Spec: authenticationv1.TokenRequestSpec{
						BoundObjectRef: &authenticationv1.BoundObjectReference{
							UID: podUID,
						},
					},
				}
				data, err := json.Marshal(tr)
				if err != nil {
					t.Fatalf("Failed to marshal token request 3: %v", err)
				}
				return string(data)
			}(),
		},
	}
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(key, value string) (*[]models.Meta, error) {
			return &metaList, nil
		})
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(key string) error {
			return fmt.Errorf("failed to delete meta by key %s: delete operation failed", key)
		})
	sat.DeleteServiceAccountToken(podUID)
}

func TestGetTokenLocally(t *testing.T) {
	assert := assert.New(t)

	name := "sa-name"
	namespace := "default"
	tr := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{
			ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
		},
	}

	now := time.Now()
	sec := func(i int64) *int64 { return &i }

	freshTR := &authenticationv1.TokenRequest{
		Spec:   authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour)), Token: "fresh-token"},
	}
	freshBytes, _ := json.Marshal(freshTR)

	newerTR := &authenticationv1.TokenRequest{
		Spec:   authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{ExpirationTimestamp: metav1.NewTime(now.Add(2 * time.Hour)), Token: "newer-token"},
	}
	newerBytes, _ := json.Marshal(newerTR)

	expiredTR := &authenticationv1.TokenRequest{
		Spec:   authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{ExpirationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
	}
	expiredBytes, _ := json.Marshal(expiredTR)

	// Within 20% of a 1h TTL → requiresRefresh returns true.
	nearExpiryTR := &authenticationv1.TokenRequest{
		Spec:   authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{ExpirationTimestamp: metav1.NewTime(now.Add(5 * time.Minute)), Token: "near-token"},
	}
	nearExpiryBytes, _ := json.Marshal(nearExpiryTR)

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	// DB error.
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return nil, errors.New("db error") })
	result, err := getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "db error")

	// nil result → no cached token.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return nil, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "no cached token")

	// Empty slice → no cached token.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{}, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "no cached token")

	// Single valid unexpired generation.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{string(freshBytes)}, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.NoError(err)
	assert.NotNil(result)
	assert.Equal("fresh-token", result.Status.Token)

	// Multiple generations → newest unexpired wins.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{string(freshBytes), string(newerBytes)}, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.NoError(err)
	assert.NotNil(result)
	assert.Equal("newer-token", result.Status.Token)

	// All expired → no un-expired cached token.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{string(expiredBytes)}, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "no un-expired cached token")

	// All invalid JSON → no un-expired cached token.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{"invalid-json"}, nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "no un-expired cached token")

	// Mixed: invalid + expired + valid → returns valid.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) {
			return []string{"invalid-json", string(expiredBytes), string(freshBytes)}, nil
		})
	result, err = getTokenLocally(name, namespace, tr)
	assert.NoError(err)
	assert.NotNil(result)
	assert.Equal("fresh-token", result.Status.Token)

	// Newest requires refresh → error; no row must be deleted.
	patches.Reset()
	var deletedKey string
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) { return []string{string(nearExpiryBytes)}, nil })
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(k string) error { deletedKey = k; return nil })
	result, err = getTokenLocally(name, namespace, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "token requires refresh")
	assert.Empty(deletedKey, "expired token rows must not be deleted during refresh trigger")
}

func TestGcExpiredTokensOnce(t *testing.T) {
	assert := assert.New(t)

	now := time.Now()

	expired := authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{
			ExpirationTimestamp: metav1.NewTime(now.Add(-time.Hour)),
		},
	}
	expiredBytes, _ := json.Marshal(expired)

	fresh := authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{
			ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour)),
		},
	}
	freshBytes, _ := json.Marshal(fresh)

	zero := authenticationv1.TokenRequest{}
	zeroBytes, _ := json.Marshal(zero)

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	// QueryAllMeta error → should not panic.
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(string, string) (*[]models.Meta, error) { return nil, errors.New("db error") })
	gcExpiredTokensOnce()

	// nil result → no-op.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(string, string) (*[]models.Meta, error) { return nil, nil })
	gcExpiredTokensOnce()

	// Expired row deleted; fresh and zero-timestamp rows untouched; invalid JSON skipped.
	patches.Reset()
	metas := []models.Meta{
		{Key: "expired-key", Value: string(expiredBytes)},
		{Key: "fresh-key", Value: string(freshBytes)},
		{Key: "zero-key", Value: string(zeroBytes)},
		{Key: "bad-key", Value: "invalid-json"},
	}
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(string, string) (*[]models.Meta, error) { return &metas, nil })
	var deletedKeys []string
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(k string) error { deletedKeys = append(deletedKeys, k); return nil })
	gcExpiredTokensOnce()
	assert.Equal([]string{"expired-key"}, deletedKeys)

	// Delete error → continues without panic.
	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(string, string) (*[]models.Meta, error) {
			return &[]models.Meta{{Key: "exp-key", Value: string(expiredBytes)}}, nil
		})
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(string) error { return errors.New("delete failed") })
	gcExpiredTokensOnce()
}

// TestTokenCoexistenceDuringRefreshWindow is the end-to-end scenario the
// per-generation key fix was designed to protect: a pod still holds the old
// bearer token while the kubelet has already written a refreshed one. Both
// rows must coexist in metaDB so MetaServer keeps accepting the old bearer
// until GC removes it after its expiry.
func TestTokenCoexistenceDuringRefreshWindow(t *testing.T) {
	assert := assert.New(t)

	now := time.Now()
	sec := func(i int64) *int64 { return &i }

	// Old generation: 5 min left — still un-expired but within the 20%-of-TTL
	// refresh threshold (requiresRefresh = true for a 1 h token).
	oldToken := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{
			ExpirationTimestamp: metav1.NewTime(now.Add(5 * time.Minute)),
			Token:               "old-bearer-token",
		},
	}
	oldTokenBytes, _ := json.Marshal(oldToken)
	oldKey := KeyFunc("sa", "ns", oldToken)

	// New generation: freshly issued, 1 h remaining — requiresRefresh = false.
	newToken := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)},
		Status: authenticationv1.TokenRequestStatus{
			ExpirationTimestamp: metav1.NewTime(now.Add(time.Hour)),
			Token:               "new-bearer-token",
		},
	}
	newTokenBytes, _ := json.Marshal(newToken)
	newKey := KeyFunc("sa", "ns", newToken)

	assert.NotEqual(oldKey, newKey, "each generation must get a distinct storage key")

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	// --- Phase 1: propagation window — both rows coexist in metaDB ---

	// getTokenLocally must return the newer generation, not the near-expiry old one.
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMetaByKeyPrefix",
		func(string) ([]string, error) {
			return []string{string(oldTokenBytes), string(newTokenBytes)}, nil
		})
	tr := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: sec(3600)}}
	got, err := getTokenLocally("sa", "ns", tr)
	assert.NoError(err)
	assert.Equal("new-bearer-token", got.Status.Token, "getTokenLocally must return the freshest generation")

	// CheckTokenExist scans all SA token rows; both bearer strings must be recognised
	// so MetaServer accepts pods still carrying the old token.
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(string, string) (*[]string, error) {
			return &[]string{string(oldTokenBytes), string(newTokenBytes)}, nil
		})
	assert.True(CheckTokenExist("old-bearer-token"), "old token must pass MetaServer auth during propagation window")
	assert.True(CheckTokenExist("new-bearer-token"), "new token must also be accepted")

	// --- Phase 2: old token's expiry passes, GC runs ---

	expiredOld := oldToken.DeepCopy()
	expiredOld.Status.ExpirationTimestamp = metav1.NewTime(now.Add(-time.Minute))
	expiredOldBytes, _ := json.Marshal(expiredOld)

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryAllMeta",
		func(string, string) (*[]models.Meta, error) {
			return &[]models.Meta{
				{Key: oldKey, Value: string(expiredOldBytes)},
				{Key: newKey, Value: string(newTokenBytes)},
			}, nil
		})
	var deletedKeys []string
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "DeleteMetaByKey",
		func(k string) error { deletedKeys = append(deletedKeys, k); return nil })
	gcExpiredTokensOnce()
	assert.Equal([]string{oldKey}, deletedKeys, "GC must remove exactly the expired old generation row")

	// After GC: old bearer rejected, new bearer still accepted.
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(string, string) (*[]string, error) {
			return &[]string{string(newTokenBytes)}, nil
		})
	assert.False(CheckTokenExist("old-bearer-token"), "old token must be rejected after GC removes its row")
	assert.True(CheckTokenExist("new-bearer-token"), "new token must remain valid after GC")
}

func TestGetServiceAccountToken(t *testing.T) {
	assert := assert.New(t)

	name := "sa-name"
	namespace := "default"
	tr := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{
			ExpirationSeconds: func() *int64 { i := int64(3600); return &i }(),
		},
	}

	fakeSender := newFakeSend()
	sat := &serviceAccountToken{send: fakeSender}

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	localToken := &authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{
			Token: "local-token",
		},
	}

	patches.ApplyFunc(newestCachedGeneration, func(n, ns string, t *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
		assert.Equal(name, n)
		assert.Equal(namespace, ns)
		assert.Equal(tr, t)
		return localToken, nil
	})

	result, err := sat.GetServiceAccountToken(namespace, name, tr)
	assert.NoError(err)
	assert.Equal(localToken, result)

	patches.Reset()
	patches.ApplyFunc(newestCachedGeneration, func(n, ns string, t *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
		return nil, errors.New("local token not found")
	})

	responseMsg := model.NewMessage("")
	remoteToken := &authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{
			Token: "remote-token",
		},
	}
	remoteTokenBytes, err := json.Marshal(remoteToken)
	if err != nil {
		t.Fatalf("Failed to marshal remote token: %v", err)
	}

	responseMsg.Content = remoteTokenBytes

	var capturedMessage *model.Message
	fakeSender.syncHandler = func(msg *model.Message) (*model.Message, error) {
		capturedMessage = msg
		return responseMsg, nil
	}

	result, err = sat.GetServiceAccountToken(namespace, name, tr)
	assert.NoError(err)
	assert.NotNil(result)
	assert.NotNil(capturedMessage)
	assert.Equal("remote-token", result.Status.Token)

	patches.Reset()
	patches.ApplyFunc(newestCachedGeneration, func(n, ns string, t *authenticationv1.TokenRequest) (*authenticationv1.TokenRequest, error) {
		return nil, errors.New("local token not found")
	})

	fakeSender.syncHandler = func(msg *model.Message) (*model.Message, error) {
		return nil, errors.New("sender error")
	}

	result, err = sat.GetServiceAccountToken(namespace, name, tr)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "sender error")
}

func TestServiceAccountGet(t *testing.T) {
	assert := assert.New(t)

	namespace := testNamespace
	name := "test-sa"
	sa := newServiceAccount(namespace)

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			assert.Equal("type", key)
			assert.Equal(model.ResourceTypeSaAccess, value)
			mockData := `{"metadata":{"namespace":"default"},"spec":{"serviceAccount":{"metadata":{"name":"test-sa"}},"serviceAccountUID":"test-uid"}}`
			return &[]string{mockData}, nil
		})

	result, err := sa.Get(name)
	assert.NoError(err)
	assert.NotNil(result)
	assert.Equal(name, result.Name)
	assert.Equal(types.UID("test-uid"), result.UID)

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			return nil, errors.New("query metadata error")
		})

	result, err = sa.Get(name)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "query metadata error")

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			return &[]string{`{"metadata":{"namespace":"other-namespace"},"spec":{"serviceAccount":{"metadata":{"name":"other-name"}}}}`}, nil
		})

	result, err = sa.Get(name)
	assert.Error(err)
	assert.Nil(result)
	assert.Contains(err.Error(), "not found")

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			return &[]string{"invalid-json"}, nil
		})

	result, err = sa.Get(name)
	assert.Error(err)
	assert.Nil(result)
}

func TestCheckTokenExist(t *testing.T) {
	assert := assert.New(t)

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	assert.False(CheckTokenExist(""))

	tr1 := authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{Token: "test-token"},
	}
	tr1Bytes, err := json.Marshal(tr1)
	if err != nil {
		t.Fatalf("Failed to marshal token request 1: %v", err)
	}

	tr2 := authenticationv1.TokenRequest{
		Status: authenticationv1.TokenRequestStatus{Token: "other-token"},
	}
	tr2Bytes, err := json.Marshal(tr2)
	if err != nil {
		t.Fatalf("Failed to marshal token request 2: %v", err)
	}

	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			assert.Equal("type", key)
			assert.Equal(model.ResourceTypeServiceAccountToken, value)
			return &[]string{string(tr1Bytes), string(tr2Bytes)}, nil
		})

	assert.True(CheckTokenExist("test-token"))
	assert.True(CheckTokenExist("other-token"))
	assert.False(CheckTokenExist("non-existent-token"))

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			return nil, errors.New("query metadata error")
		})
	assert.False(CheckTokenExist("test-token"))

	patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.MetaService)(nil)), "QueryMeta",
		func(key, value string) (*[]string, error) {
			return &[]string{"invalid-json"}, nil
		})
	assert.False(CheckTokenExist("test-token"))
}
