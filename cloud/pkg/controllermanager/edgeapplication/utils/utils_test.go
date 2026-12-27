package utils

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
)

func TestIsNodeSelected(t *testing.T) {
	regionIn := func(region string) []metav1.LabelSelectorRequirement {
		return []metav1.LabelSelectorRequirement{
			{Key: "region", Operator: metav1.LabelSelectorOpIn, Values: []string{region}},
		}
	}
	node := corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name:   "edge-1",
		Labels: map[string]string{"region": "east", "arch": "arm64"},
	}}

	tests := []struct {
		name     string
		selector metav1.LabelSelector
		want     bool
	}{
		{
			name:     "matchLabels match",
			selector: metav1.LabelSelector{MatchLabels: map[string]string{"region": "east"}},
			want:     true,
		},
		{
			name:     "matchLabels do not match",
			selector: metav1.LabelSelector{MatchLabels: map[string]string{"region": "south"}},
			want:     false,
		},
		{
			name:     "matchExpressions match",
			selector: metav1.LabelSelector{MatchExpressions: regionIn("east")},
			want:     true,
		},
		{
			name:     "matchExpressions do not match",
			selector: metav1.LabelSelector{MatchExpressions: regionIn("south")},
			want:     false,
		},
		{
			name: "matchLabels match but matchExpressions do not",
			selector: metav1.LabelSelector{
				MatchLabels:      map[string]string{"arch": "arm64"},
				MatchExpressions: regionIn("south"),
			},
			want: false,
		},
		{
			name:     "selector is not set",
			selector: metav1.LabelSelector{},
			want:     false,
		},
		{
			name: "invalid operator",
			selector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "region", Operator: "Invalid", Values: []string{"east"}},
			}},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := appsv1alpha1.EdgeApplication{}
			app.Spec.WorkloadScope.TargetNodeLabels = []appsv1alpha1.TargetNodeLabel{{LabelSelector: tt.selector}}
			if got := IsNodeSelected(app, node); got != tt.want {
				t.Errorf("IsNodeSelected() = %v, want %v", got, tt.want)
			}
		})
	}
}
