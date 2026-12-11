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
	"net"
	"net/url"
	"strconv"

	"github.com/kubeedge/kubeedge/common/constants"
)

const (
	edgedScheme = "http"
	edgedHost   = "127.0.0.1"
)

// localEdgedURL builds the URL to request for a connection that the tunnel
// peer asked for. Only the path and the query are taken from the requested
// URL, the scheme and the host are those of the edged server on this node.
// CloudStream sets the same scheme and host on every connection it sends, so
// the result matches what a tunnel server asks for and the host it names
// cannot be used to reach anything but edged.
func localEdgedURL(requested url.URL) string {
	local := url.URL{
		Scheme:   edgedScheme,
		Host:     net.JoinHostPort(edgedHost, strconv.Itoa(constants.ServerPort)),
		Path:     requested.Path,
		RawPath:  requested.RawPath,
		RawQuery: requested.RawQuery,
	}
	return local.String()
}
