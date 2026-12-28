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

package utils

import (
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// HideInvalidValues replaces an Invalid error of the API server with the fields it is
// about. The message quotes their values: for an immutable pod template, all of it.
func HideInvalidValues(err error) error {
	if !apierrors.IsInvalid(err) {
		return err
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil {
		return errors.New("the API server refused the object as invalid")
	}
	details := status.Status().Details
	causes := make([]string, 0, len(details.Causes))
	for _, cause := range details.Causes {
		causes = append(causes, fmt.Sprintf("%s: %s", cause.Field, cause.Type))
	}
	return fmt.Errorf("%s %q is invalid: [%s]", details.Kind, details.Name, strings.Join(causes, ", "))
}
