package overridemanager

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/nodegroup"
)

type NodeSelectorOverrider struct{}

func (o *NodeSelectorOverrider) ApplyOverrides(rawObj *unstructured.Unstructured, overriders OverriderInfo) error {
	deploymentObj, err := ConvertToDeployment(rawObj)
	if err != nil {
		return fmt.Errorf("failed to convert Deployment from unstructured object: %v", err)
	}
	switch rawObj.GetKind() {
	case "Deployment":
		if overriders.TargetNodeGroup != "" {
			if deploymentObj.Spec.Template.Spec.NodeSelector == nil {
				deploymentObj.Spec.Template.Spec.NodeSelector = make(map[string]string)
			}
			deploymentObj.Spec.Template.Spec.NodeSelector[nodegroup.LabelBelongingTo] = overriders.TargetNodeGroup
		}
		if len(overriders.TargetNodeLabelSelector.MatchLabels) > 0 {
			nodeAffinity := &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{
						{
							MatchExpressions: []corev1.NodeSelectorRequirement{},
						},
					},
				},
			}

			for key, value := range overriders.TargetNodeLabelSelector.MatchLabels {
				nodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions =
					append(nodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions,
						corev1.NodeSelectorRequirement{
							Key:      key,
							Operator: corev1.NodeSelectorOpIn,
							Values:   []string{value},
						})
			}

			if deploymentObj.Spec.Template.Spec.Affinity == nil {
				deploymentObj.Spec.Template.Spec.Affinity = &corev1.Affinity{}
			}
			affinity := deploymentObj.Spec.Template.Spec.Affinity
			if affinity.NodeAffinity == nil {
				affinity.NodeAffinity = &corev1.NodeAffinity{}
			}
			required := affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
			target := nodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
			if required == nil {
				affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = target
			} else {
				// Terms are ORed, so each alternative must also match the target.
				// An empty term matches no nodes and must stay empty.
				for i := range required.NodeSelectorTerms {
					term := &required.NodeSelectorTerms[i]
					if len(term.MatchExpressions) == 0 && len(term.MatchFields) == 0 {
						continue
					}
					term.MatchExpressions = append(term.MatchExpressions, target.NodeSelectorTerms[0].MatchExpressions...)
				}
			}
		}
		unstructuredObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(deploymentObj)
		if err != nil {
			return err
		}
		rawObj.Object = unstructuredObj

	default:
		return fmt.Errorf("cannot override nodeselector for obj of gvk %s", rawObj.GroupVersionKind())
	}

	return nil
}
