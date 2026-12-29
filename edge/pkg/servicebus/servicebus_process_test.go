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

package servicebus

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	beehiveModel "github.com/kubeedge/beehive/pkg/core/model"
	commonType "github.com/kubeedge/kubeedge/common/types"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
)

// TestProcessMessageTargetWithColon checks that processMessage forwards a
// request to the local service when the resource is "<port>:<path>" and the
// path itself contains a colon. Colons are valid in URL paths (for example the
// custom method in "/v1/models/resnet:predict") and in query values.
func TestProcessMessageTargetWithColon(t *testing.T) {
	const hubStub = "servicebus-test-hub"

	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(&common.ModuleInfo{
		ModuleName: hubStub,
		ModuleType: common.MsgCtxTypeChannel,
	})
	beehiveContext.AddModuleGroup(hubStub, modules.HubGroup)
	t.Cleanup(func() { beehiveContext.Cleanup(hubStub) })

	oldClient := uc.Client
	uc.Client = &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(func() { uc.Client = oldClient })

	tests := []struct {
		name      string
		target    string
		wantPath  string
		wantQuery string
	}{
		{
			name:     "path without colon",
			target:   "/v1/models/resnet",
			wantPath: "/v1/models/resnet",
		},
		{
			name:     "colon in path",
			target:   "/v1/models/resnet:predict",
			wantPath: "/v1/models/resnet:predict",
		},
		{
			name:      "colon in query value",
			target:    "/events?since=10:30",
			wantPath:  "/events",
			wantQuery: "since=10:30",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotQuery string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
				_, _ = w.Write([]byte("served"))
			}))
			defer server.Close()
			port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)

			msg := beehiveModel.NewMessage("").
				BuildRouter(sourceType, modules.UserGroup, port+":"+tt.target, http.MethodGet).
				FillBody(commonType.HTTPRequest{Method: http.MethodGet})

			processMessage(msg)

			respCh := make(chan beehiveModel.Message, 1)
			go func() {
				resp, err := beehiveContext.Receive(hubStub)
				if err == nil {
					respCh <- resp
				}
			}()
			var resp beehiveModel.Message
			select {
			case resp = <-respCh:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for the response message")
			}

			content, err := resp.GetContentData()
			if err != nil {
				t.Fatalf("failed to get response content: %v", err)
			}
			var httpResp commonType.HTTPResponse
			if err := json.Unmarshal(content, &httpResp); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}
			if httpResp.StatusCode != http.StatusOK {
				t.Fatalf("expected status %d, got %d with body %q",
					http.StatusOK, httpResp.StatusCode, string(httpResp.Body))
			}
			if string(httpResp.Body) != "served" {
				t.Errorf("expected body %q, got %q", "served", string(httpResp.Body))
			}
			if gotPath != tt.wantPath || gotQuery != tt.wantQuery {
				t.Errorf("service got path %q query %q, want path %q query %q",
					gotPath, gotQuery, tt.wantPath, tt.wantQuery)
			}
		})
	}
}

// TestProcessMessageConfinesTargetToLocalhost checks that processMessage keeps
// the request on the local service. The target path is copied from the Rule, so
// a path that starts with "@" must not be able to turn "127.0.0.1:<port>" into
// the userinfo of the request URL and send the request, with its headers and
// body, to another host.
func TestProcessMessageConfinesTargetToLocalhost(t *testing.T) {
	const hubStub = "servicebus-confine-hub"

	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(&common.ModuleInfo{
		ModuleName: hubStub,
		ModuleType: common.MsgCtxTypeChannel,
	})
	beehiveContext.AddModuleGroup(hubStub, modules.HubGroup)
	t.Cleanup(func() { beehiveContext.Cleanup(hubStub) })

	oldClient := uc.Client
	uc.Client = &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(func() { uc.Client = oldClient })

	var foreignHits int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&foreignHits, 1)
		_, _ = w.Write([]byte("foreign"))
	}))
	defer foreign.Close()
	foreignHost := foreign.Listener.Addr().String()

	var localHits int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&localHits, 1)
		_, _ = w.Write([]byte("local"))
	}))
	defer local.Close()
	localPort := strconv.Itoa(local.Listener.Addr().(*net.TCPAddr).Port)

	resource := localPort + ":@" + foreignHost + "/latest/meta-data/"
	msg := beehiveModel.NewMessage("").
		BuildRouter(sourceType, modules.UserGroup, resource, http.MethodGet).
		FillBody(commonType.HTTPRequest{Method: http.MethodGet})

	processMessage(msg)

	respCh := make(chan beehiveModel.Message, 1)
	go func() {
		resp, err := beehiveContext.Receive(hubStub)
		if err == nil {
			respCh <- resp
		}
	}()
	select {
	case resp := <-respCh:
		content, err := resp.GetContentData()
		if err != nil {
			t.Fatalf("failed to get response content: %v", err)
		}
		var httpResp commonType.HTTPResponse
		if err := json.Unmarshal(content, &httpResp); err != nil {
			t.Fatalf("failed to unmarshal response: %v", err)
		}
		if string(httpResp.Body) == "foreign" {
			t.Errorf("the response was served by %s", foreignHost)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the response message")
	}

	if hits := atomic.LoadInt32(&foreignHits); hits != 0 {
		t.Errorf("resource %q reached %s %d time(s), want 0", resource, foreignHost, hits)
	}
	if atomic.LoadInt32(&localHits) != 1 {
		t.Errorf("the local service was requested %d time(s), want 1", atomic.LoadInt32(&localHits))
	}
}

// TestLocalTargetURL covers the URL that processMessage forwards a router
// message to, including the paths and ports that must be rejected or escaped.
func TestLocalTargetURL(t *testing.T) {
	tests := []struct {
		name    string
		port    string
		target  string
		want    string
		wantErr bool
	}{
		{name: "plain path", port: "8080", target: "/v1/models", want: "http://127.0.0.1:8080/v1/models"},
		{name: "colon in path", port: "8080", target: "/v1/models/bert:classify", want: "http://127.0.0.1:8080/v1/models/bert:classify"},
		{name: "query is kept", port: "8080", target: "/events?since=10:30", want: "http://127.0.0.1:8080/events?since=10:30"},
		{name: "empty path", port: "8080", target: "", want: "http://127.0.0.1:8080/"},
		{name: "relative path is rooted", port: "8080", target: "v1/models", want: "http://127.0.0.1:8080/v1/models"},
		{name: "userinfo in path", port: "8080", target: "@169.254.169.254/latest/meta-data/", want: "http://127.0.0.1:8080/@169.254.169.254/latest/meta-data/"},
		{name: "userinfo in port", port: "80@169.254.169.254", target: "/latest/meta-data/", wantErr: true},
		{name: "port out of range", port: "70000", target: "/metrics", wantErr: true},
		{name: "port is not a number", port: "abcd", target: "/metrics", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := localTargetURL(tt.port, tt.target)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got url %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got url %q, want %q", got, tt.want)
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatalf("the built url does not parse: %v", err)
			}
			if parsed.Host != "127.0.0.1:"+tt.port || parsed.User != nil {
				t.Errorf("url %q resolves to host %q user %v", got, parsed.Host, parsed.User)
			}
		})
	}
}
