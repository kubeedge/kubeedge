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

package stream

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLocalEdgedURL(t *testing.T) {
	assert := assert.New(t)

	cases := []struct {
		name      string
		requested url.URL
		want      string
	}{
		{
			name: "url sent by cloudstream is kept",
			requested: url.URL{
				Scheme:   "http",
				Host:     "127.0.0.1:10350",
				Path:     "/containerLogs/default/nginx/nginx",
				RawQuery: "follow=true&tailLines=10",
			},
			want: "http://127.0.0.1:10350/containerLogs/default/nginx/nginx?follow=true&tailLines=10",
		},
		{
			name: "another host and scheme are replaced",
			requested: url.URL{
				Scheme: "https",
				Host:   "10.0.0.9:8443",
				Path:   "/metrics",
			},
			want: "http://127.0.0.1:10350/metrics",
		},
		{
			name: "userinfo and fragment are dropped",
			requested: url.URL{
				Scheme:   "https",
				User:     url.UserPassword("edge", "secret"),
				Host:     "169.254.169.254",
				Path:     "/exec/default/nginx/nginx",
				Fragment: "127.0.0.1:10350",
			},
			want: "http://127.0.0.1:10350/exec/default/nginx/nginx",
		},
		{
			name:      "opaque host is dropped",
			requested: url.URL{Scheme: "https", Opaque: "//10.0.0.9/metrics"},
			want:      "http://127.0.0.1:10350",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(_ *testing.T) {
			assert.Equal(c.want, localEdgedURL(c.requested))
		})
	}
}
