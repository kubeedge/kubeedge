package overridemanager

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func newTestDeployment(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("failed to convert Deployment: %v", err)
	}
	return &unstructured.Unstructured{Object: obj}
}

func regionIn(region string) metav1.LabelSelector {
	return metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "region", Operator: metav1.LabelSelectorOpIn, Values: []string{region}},
		},
	}
}

func TestNodeSelectorOverriderTargetNodeLabels(t *testing.T) {
	tests := []struct {
		name     string
		selector metav1.LabelSelector
	}{
		{
			name:     "matchLabels",
			selector: metav1.LabelSelector{MatchLabels: map[string]string{"region": "east"}},
		},
		{
			name:     "matchExpressions",
			selector: regionIn("east"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj := newTestDeployment(t)
			err := (&NodeSelectorOverrider{}).ApplyOverrides(obj, OverriderInfo{TargetNodeLabelSelector: tt.selector})
			if err != nil {
				t.Fatalf("ApplyOverrides returned an error: %v", err)
			}
			deployment, err := ConvertToDeployment(obj)
			if err != nil {
				t.Fatalf("failed to convert the result: %v", err)
			}

			affinity := deployment.Spec.Template.Spec.Affinity
			if affinity == nil || affinity.NodeAffinity == nil ||
				affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
				t.Fatal("the pod has no required node affinity, so it can be scheduled to any node")
			}
			terms := affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
			if len(terms) != 1 || len(terms[0].MatchExpressions) != 1 {
				t.Fatalf("expected one term with one expression, got %+v", terms)
			}
			got := terms[0].MatchExpressions[0]
			if got.Key != "region" || got.Operator != corev1.NodeSelectorOpIn ||
				len(got.Values) != 1 || got.Values[0] != "east" {
				t.Errorf("expected region In [east], got %+v", got)
			}
		})
	}
}

func TestNameOverriderTargetNodeLabelsAreDistinct(t *testing.T) {
	tests := []struct {
		name        string
		east, south metav1.LabelSelector
	}{
		{
			name:  "matchLabels",
			east:  metav1.LabelSelector{MatchLabels: map[string]string{"region": "east"}},
			south: metav1.LabelSelector{MatchLabels: map[string]string{"region": "south"}},
		},
		{
			name:  "matchExpressions",
			east:  regionIn("east"),
			south: regionIn("south"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var names []string
			for _, selector := range []metav1.LabelSelector{tt.east, tt.south} {
				obj := newTestDeployment(t)
				if err := (&NameOverrider{}).ApplyOverrides(obj, OverriderInfo{TargetNodeLabelSelector: selector}); err != nil {
					t.Fatalf("ApplyOverrides returned an error: %v", err)
				}
				names = append(names, obj.GetName())
			}
			if names[0] == names[1] {
				t.Errorf("two different targets produced the same Deployment name %q", names[0])
			}
		})
	}
}

func TestNameOverriderSuffixIsStable(t *testing.T) {
	expr := func(key string, op metav1.LabelSelectorOperator, values ...string) metav1.LabelSelectorRequirement {
		return metav1.LabelSelectorRequirement{Key: key, Operator: op, Values: values}
	}

	// Workloads that only use matchLabels must keep their current name.
	matchLabels := map[string]string{"region": "east", "arch": "arm64"}
	if got, want := createSuffixFromLabelSelector(metav1.LabelSelector{MatchLabels: matchLabels}),
		CreateSuffixFromLabels(matchLabels); got != want {
		t.Errorf("matchLabels suffix = %q, want %q", got, want)
	}

	// The order of the requirements and of their values must not matter.
	first := createSuffixFromLabelSelector(metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		expr("region", metav1.LabelSelectorOpIn, "east", "west"),
		expr("gpu", metav1.LabelSelectorOpExists),
	}})
	second := createSuffixFromLabelSelector(metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		expr("gpu", metav1.LabelSelectorOpExists),
		expr("region", metav1.LabelSelectorOpIn, "west", "east"),
	}})
	if first != second {
		t.Errorf("the same selector in another order gave %q and %q", first, second)
	}

	// The operator must be part of the suffix.
	in := createSuffixFromLabelSelector(metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		expr("region", metav1.LabelSelectorOpIn, "east")}})
	notIn := createSuffixFromLabelSelector(metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		expr("region", metav1.LabelSelectorOpNotIn, "east")}})
	if in == notIn {
		t.Errorf("In and NotIn gave the same suffix %q", in)
	}
}
