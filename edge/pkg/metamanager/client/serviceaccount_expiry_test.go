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

package client

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gopkg.in/square/go-jose.v2"
	"gopkg.in/square/go-jose.v2/jwt"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/kubernetes/pkg/serviceaccount"

	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

// The API server signs a default token for a year and reports an hour.
const (
	year        = serviceaccount.ExpirationExtensionSeconds * time.Second
	reportedTTL = time.Duration(projectedTTL) * time.Second
)

// setClock starts a stubbed clock at a whole second and returns a function that advances it.
func setClock(t *testing.T) func(time.Duration) {
	t.Helper()
	current := time.Now().Truncate(time.Second)
	now = func() time.Time { return current }
	t.Cleanup(func() { now = time.Now })
	return func(d time.Duration) { current = current.Add(d) }
}

// signedToken returns a JWT with the given claims.
func signedToken(t *testing.T, claims jwt.Claims) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("0123456789abcdef0123456789abcdef")}, nil)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	token, err := jwt.Signed(signer).Claims(claims).CompactSerialize()
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return token
}

// podSpec is what kubelet asks for when it mounts a token volume of pod uid.
func podSpec(uid types.UID, ttl time.Duration, audiences ...string) *authenticationv1.TokenRequest {
	tr := specOf(int64(ttl.Seconds()))
	tr.Spec.Audiences = audiences
	tr.Spec.BoundObjectRef = &authenticationv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: "pod", UID: uid}
	return tr
}

// issue fills in the reply of the API server: a token signed for lifetime, reported to expire
// after the TTL of the request.
func issue(t *testing.T, spec *authenticationv1.TokenRequest, lifetime time.Duration) *authenticationv1.TokenRequest {
	t.Helper()
	tr := spec.DeepCopy()
	tr.Status = authenticationv1.TokenRequestStatus{
		Token: signedToken(t, jwt.Claims{
			Subject:  string(spec.Spec.BoundObjectRef.UID),
			Audience: spec.Spec.Audiences,
			IssuedAt: jwt.NewNumericDate(now()),
			Expiry:   jwt.NewNumericDate(now().Add(lifetime)),
		}),
		ExpirationTimestamp: metav1.NewTime(now().Add(time.Duration(*spec.Spec.ExpirationSeconds) * time.Second)),
	}
	return tr
}

func storeRow(t *testing.T, key, resType string, obj interface{}) {
	t.Helper()
	value, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal %s: %v", key, err)
	}
	meta := &models.Meta{Key: key, Type: resType, Value: string(value)}
	if err := dbclient.NewMetaService().InsertOrUpdate(meta); err != nil {
		t.Fatalf("save meta: %v", err)
	}
}

func podKey(uid types.UID) string {
	return fmt.Sprintf("default/%s/%s", model.ResourceTypePod, uid)
}

// storePod caches the pod that a token is bound to.
func storePod(t *testing.T, spec *authenticationv1.TokenRequest) {
	t.Helper()
	uid := spec.Spec.BoundObjectRef.UID
	storeRow(t, podKey(uid), model.ResourceTypePod, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: string(uid), UID: uid}})
}

// issueAndStore caches the pod and a token for it the way metamanager stores a reply.
func issueAndStore(t *testing.T, name string, spec *authenticationv1.TokenRequest, lifetime time.Duration) *authenticationv1.TokenRequest {
	t.Helper()
	storePod(t, spec)
	tr := issue(t, spec, lifetime)
	storeRow(t, KeyFunc(name, "default", tr), model.ResourceTypeServiceAccountToken, tr)
	return tr
}

func countRows(t *testing.T, name string) int {
	t.Helper()
	rows, err := dbclient.NewMetaService().QueryMetaByKeyPrefix(fmt.Sprintf("%q/", name))
	if err != nil {
		t.Fatalf("query by prefix: %v", err)
	}
	return len(rows)
}

// tokenOffline is the token a pod mounts on a node cut off from the cloud. The new client
// has no memory of earlier requests, as after an edgecore restart.
func tokenOffline(name string, spec *authenticationv1.TokenRequest) (string, error) {
	tr, err := (&serviceAccountToken{send: offlineSend{}}).GetServiceAccountToken("default", name, spec)
	if err != nil {
		return "", err
	}
	return tr.Status.Token, nil
}

func TestDefaultTokenOutlivesReportedExpiryOffline(t *testing.T) {
	advance := setClock(t)
	const name = "default-token"
	spec := podSpec("default-token-uid", reportedTTL)
	token := issueAndStore(t, name, spec, year).Status.Token

	for _, outage := range []time.Duration{reportedTTL + time.Second, 25 * time.Hour, year - 27*time.Hour} {
		advance(outage)
		gcExpiredTokensOnce()
		if !CheckTokenExist(token) {
			t.Fatalf("%v later: MetaServer refuses the running pod's token", outage)
		}
		if got, err := tokenOffline(name, spec); err != nil || got != token {
			t.Fatalf("%v later: a restarted pod gets no cached token: %v", outage, err)
		}
	}

	advance(2 * time.Hour)
	if _, err := tokenOffline(name, spec); err == nil {
		t.Error("a token past its own exp is still served")
	}
	gcExpiredTokensOnce()
	if n := countRows(t, name); n != 0 {
		t.Errorf("rows past the token's own exp = %d, want 0", n)
	}
}

// The first refresh after an outage must not cut off pods that still hold the previous token.
func TestReconnectKeepsPreviousTokenForAWhile(t *testing.T) {
	advance := setClock(t)
	const name = "reconnect"
	spec := podSpec("reconnect-uid", reportedTTL)
	previous := issueAndStore(t, name, spec, year).Status.Token
	advance(25 * time.Hour)
	current := issueAndStore(t, name, spec, year).Status.Token

	advance(10 * time.Minute)
	gcExpiredTokensOnce()
	if !CheckTokenExist(previous) || !CheckTokenExist(current) {
		t.Error("a token is refused while pods pick up the new one")
	}
	advance(5 * time.Minute)
	gcExpiredTokensOnce()
	if CheckTokenExist(previous) || !CheckTokenExist(current) {
		t.Error("want only the current token after the overlap")
	}
}

// A year of refreshes must not pile up, and online the refresh follows the reported expiry.
func TestOnlineRefreshKeepsFewGenerations(t *testing.T) {
	advance := setClock(t)
	const name = "online-refresh"
	spec := podSpec("online-refresh-uid", reportedTTL)

	refreshes := 0
	c := &serviceAccountToken{send: &fakeSend{syncHandler: func(req *model.Message) (*model.Message, error) {
		refreshes++
		return model.NewMessage(req.GetID()).FillBody(issueAndStore(t, name, spec, year)), nil
	}}}

	var previous, current string
	for i := 0; i < 48*60; i++ {
		tr, err := c.GetServiceAccountToken("default", name, spec)
		if err != nil {
			t.Fatalf("GetServiceAccountToken: %v", err)
		}
		if tr.Status.Token != current {
			previous, current = current, tr.Status.Token
			if previous != "" && !CheckTokenExist(previous) {
				t.Fatal("the previous token is refused right after a refresh")
			}
		}
		gcExpiredTokensOnce()
		if n := countRows(t, name); n > 2 {
			t.Fatalf("minute %d: %d rows, want the newest and those before their reported expiry", i, n)
		}
		advance(time.Minute)
	}
	// 80% of 3607 s is 48.1 min, so a refresh happens every 49 minutes.
	if want := 48*60/49 + 1; refreshes != want {
		t.Errorf("refreshes in 48 hours = %d, want %d", refreshes, want)
	}

	advance(reportedTTL)
	gcExpiredTokensOnce()
	if n := countRows(t, name); n != 1 || !CheckTokenExist(current) {
		t.Errorf("rows after the last reported expiry = %d, want only the newest", n)
	}
}

// Earlier builds stored a token without a generation in the key, or under the default audiences
// of the API server's reply.
func TestRowsOfEarlierBuilds(t *testing.T) {
	advance := setClock(t)
	const name = "earlier-build"
	spec := podSpec("earlier-build-uid", reportedTTL)

	oldest := issue(t, spec, year)
	storeRow(t, baseKey(name, "default", spec), model.ResourceTypeServiceAccountToken, oldest)
	withAudience := podSpec("earlier-build-uid", reportedTTL, "https://kubernetes.default.svc")
	otherSpec := issueAndStore(t, name, withAudience, year).Status.Token

	advance(2 * time.Hour)
	gcExpiredTokensOnce()
	if got, err := tokenOffline(name, spec); err != nil || got != oldest.Status.Token {
		t.Fatalf("the row without a generation is not served: %v", err)
	}
	if !CheckTokenExist(otherSpec) {
		t.Error("the only token of another audience was deleted")
	}

	// The first refresh by this build replaces the row without a generation.
	newest := issueAndStore(t, name, spec, year).Status.Token
	advance(reportedTTL / 4)
	gcExpiredTokensOnce()
	if CheckTokenExist(oldest.Status.Token) {
		t.Error("the superseded row of the earlier build stays")
	}
	if got, err := tokenOffline(name, spec); err != nil || got != newest {
		t.Errorf("the refreshed token is not served: %v", err)
	}
	if n := countRows(t, name); n != 2 {
		t.Errorf("rows = %d, want one per logical token", n)
	}
}

// A newer generation that expired by its own exp must not shadow an older usable one.
func TestExpiredNewestGenerationYieldsToUsableOne(t *testing.T) {
	advance := setClock(t)
	const name = "shorter-newest"
	spec := podSpec("shorter-newest-uid", reportedTTL)
	extended := issueAndStore(t, name, spec, year).Status.Token
	advance(time.Minute)
	issueAndStore(t, name, spec, reportedTTL)

	advance(25 * time.Hour)
	gcExpiredTokensOnce()
	if got, err := tokenOffline(name, spec); err != nil || got != extended {
		t.Errorf("the usable generation is not served: %v", err)
	}
	if n := countRows(t, name); n != 1 {
		t.Errorf("rows = %d, want only the usable generation", n)
	}
}

// Tokens that the API server does not extend, or whose exp is unknown, end at their reported expiry.
func TestTokensWithoutExtensionEndAtReportedExpiry(t *testing.T) {
	for name, tc := range map[string]struct {
		spec  *authenticationv1.TokenRequest
		token string
	}{
		"48h":             {spec: podSpec("48h-uid", 48*time.Hour)},
		"custom audience": {spec: podSpec("audience-uid", 10*time.Minute, "vault")},
		"not a JWT":       {spec: podSpec("opaque-uid", reportedTTL), token: "opaque"},
		"no exp":          {spec: podSpec("no-exp-uid", reportedTTL), token: signedToken(t, jwt.Claims{Subject: "sa"})},
		"claims not JSON": {spec: podSpec("bad-claims-uid", reportedTTL), token: "eyJhbGciOiJIUzI1NiJ9.bm90IGpzb24.c2ln"},
	} {
		t.Run(name, func(t *testing.T) {
			advance := setClock(t)
			storePod(t, tc.spec)
			ttl := time.Duration(*tc.spec.Spec.ExpirationSeconds) * time.Second
			tr := issue(t, tc.spec, ttl)
			if tc.token != "" {
				tr.Status.Token = tc.token
			}
			token := tr.Status.Token
			storeRow(t, KeyFunc(name, "default", tr), model.ResourceTypeServiceAccountToken, tr)

			advance(ttl - time.Second)
			gcExpiredTokensOnce()
			if got, err := tokenOffline(name, tc.spec); err != nil || got != token || !CheckTokenExist(token) {
				t.Fatalf("not usable before its expiry: %v", err)
			}
			advance(time.Second)
			if _, err := tokenOffline(name, tc.spec); err == nil {
				t.Error("still served at its expiry")
			}
			gcExpiredTokensOnce()
			if CheckTokenExist(token) {
				t.Error("still cached after its expiry")
			}
		})
	}
}

func TestDeletedPodLosesAllGenerations(t *testing.T) {
	advance := setClock(t)
	const name = "deleted-pod"
	issueAndStore(t, name, podSpec("deleted-uid", reportedTTL), year)
	advance(50 * time.Minute)
	issueAndStore(t, name, podSpec("deleted-uid", reportedTTL), year)
	kept := issueAndStore(t, name, podSpec("kept-uid", reportedTTL), year).Status.Token

	(&serviceAccountToken{}).DeleteServiceAccountToken("deleted-uid")
	if n := countRows(t, name); n != 1 || !CheckTokenExist(kept) {
		t.Errorf("rows = %d, want only the other pod's", n)
	}
}

// Kubelet does not report a pod that was deleted while edgecore was down, so nothing but the GC
// removes its tokens.
func TestTokensOfLostPodEndAtReportedExpiry(t *testing.T) {
	advance := setClock(t)
	const name = "lost-pod"
	issueAndStore(t, name, podSpec("lost-uid", reportedTTL), year)
	kept := issueAndStore(t, name, podSpec("present-uid", reportedTTL), year).Status.Token
	unbound := podSpec("unbound-uid", reportedTTL)
	tr := issue(t, unbound, year)
	tr.Spec.BoundObjectRef = nil
	storeRow(t, KeyFunc(name, "default", tr), model.ResourceTypeServiceAccountToken, tr)
	if err := dbclient.NewMetaService().DeleteMetaByKey(podKey("lost-uid")); err != nil {
		t.Fatalf("delete pod: %v", err)
	}

	advance(reportedTTL - time.Second)
	gcExpiredTokensOnce()
	if n := countRows(t, name); n != 3 {
		t.Errorf("rows before the reported expiry = %d, want 3", n)
	}
	advance(time.Second)
	gcExpiredTokensOnce()
	if n := countRows(t, name); n != 1 || !CheckTokenExist(kept) {
		t.Errorf("rows after the reported expiry = %d, want only the present pod's", n)
	}
}
