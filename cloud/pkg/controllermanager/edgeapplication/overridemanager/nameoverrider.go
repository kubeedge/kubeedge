package overridemanager

import (
	"crypto/sha256"
	"fmt"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type NameOverrider struct{}

func (o *NameOverrider) ApplyOverrides(rawObj *unstructured.Unstructured, overriders OverriderInfo) error {
	oldName := rawObj.GetName()
	if overriders.TargetNodeGroup != "" {
		newName := fmt.Sprintf("%s-%s", oldName, overriders.TargetNodeGroup)
		rawObj.SetName(newName)
	}
	if len(overriders.TargetNodeLabelSelector.MatchLabels) > 0 ||
		len(overriders.TargetNodeLabelSelector.MatchExpressions) > 0 {
		suffix := createSuffixFromLabelSelector(overriders.TargetNodeLabelSelector)
		newName := fmt.Sprintf("%s-%s", oldName, suffix)
		rawObj.SetName(newName)
	}

	return nil
}
func CreateSuffixFromLabels(labels map[string]string) string {
	// Sort keys for deterministic hash
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// Create hash from labels
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte(labels[k]))
	}

	return fmt.Sprintf("ls-%x", h.Sum(nil)[:4]) // ls prefix indicates LabelSelector
}

// createSuffixFromLabelSelector returns the same suffix as CreateSuffixFromLabels when the selector
// has no matchExpressions, so that the names of existing workloads do not change.
func createSuffixFromLabelSelector(selector metav1.LabelSelector) string {
	if len(selector.MatchExpressions) == 0 {
		return CreateSuffixFromLabels(selector.MatchLabels)
	}

	// Sort the requirements and their values, their order has no meaning
	requirements := make([]string, 0, len(selector.MatchLabels)+len(selector.MatchExpressions))
	for k, v := range selector.MatchLabels {
		requirements = append(requirements, fmt.Sprintf("%q=%q", k, v))
	}
	for _, expr := range selector.MatchExpressions {
		values := append([]string{}, expr.Values...)
		sort.Strings(values)
		requirements = append(requirements, fmt.Sprintf("%q %s %q", expr.Key, expr.Operator, values))
	}
	sort.Strings(requirements)

	h := sha256.New()
	for _, r := range requirements {
		h.Write([]byte(r))
	}

	return fmt.Sprintf("ls-%x", h.Sum(nil)[:4])
}
