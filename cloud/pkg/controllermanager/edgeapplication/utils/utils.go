package utils

import (
	"fmt"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/klog/v2"

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/overridemanager"
)

type ResourceInfo struct {
	// Ordinal is the index of the template of this resource in
	// the manifests of EdgeApplication.
	Ordinal   int    `json:"ordinal"`
	Group     string `json:"group"`
	Version   string `json:"version"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (c *ResourceInfo) String() string {
	return fmt.Sprintf("%d, %s/%s, kind=%s, namespace=%s, name=%s", c.Ordinal, c.Group, c.Version, c.Kind, c.Namespace, c.Name)
}

type TemplateInfo struct {
	Ordinal  int
	Template *unstructured.Unstructured
}

func IsNodeSelected(edgeapp appsv1alpha1.EdgeApplication, node core.Node) bool {
	for _, selector := range edgeapp.Spec.WorkloadScope.TargetNodeLabels {
		if selector.LabelSelector.MatchLabels != nil {
			selected := true
			// Check if all labels in the selector are matched by the node's labels
			for key, value := range selector.LabelSelector.MatchLabels {
				if _, ok := node.Labels[key]; !ok {
					selected = false
					break
				}
				if node.Labels[key] != value {
					selected = false
					break
				}
			}
			// If this node is selected by the edgeapplication, no need to check other selectors
			if selected {
				return true
			}
		}
	}
	return false
}

func GetAllOverriders(edgeApp *appsv1alpha1.EdgeApplication) []overridemanager.OverriderInfo {
	infos := make([]overridemanager.OverriderInfo, 0)

	// Handle overriders from TargetNodeGroups
	for index := range edgeApp.Spec.WorkloadScope.TargetNodeGroups {
		copied := edgeApp.Spec.WorkloadScope.TargetNodeGroups[index].Overriders.DeepCopy()
		infos = append(infos, overridemanager.OverriderInfo{
			TargetNodeGroup: edgeApp.Spec.WorkloadScope.TargetNodeGroups[index].Name,
			Overriders:      copied,
		})
	}

	// Handle overriders from TargetNodeLabels
	for index := range edgeApp.Spec.WorkloadScope.TargetNodeLabels {
		labelSelector := edgeApp.Spec.WorkloadScope.TargetNodeLabels[index].LabelSelector
		copied := edgeApp.Spec.WorkloadScope.TargetNodeLabels[index].Overriders.DeepCopy()

		infos = append(infos, overridemanager.OverriderInfo{
			TargetNodeLabelSelector: labelSelector,
			Overriders:              copied,
		})
	}

	return infos
}
func GetContainedResourceInfos(edgeApp *appsv1alpha1.EdgeApplication, yamlSerializer runtime.Serializer) ([]ResourceInfo, error) {
	tmplInfos, err := GetTemplatesInfosOfEdgeApp(edgeApp, yamlSerializer)
	if err != nil {
		return nil, fmt.Errorf("failed to get contained objs, %v", err)
	}
	infos := []ResourceInfo{}
	for _, tmplInfo := range tmplInfos {
		infos = append(infos, GetResourceInfoOfTemplateInfo(tmplInfo))
	}
	return infos, nil
}

func GetResourceInfoOfTemplateInfo(tmplInfo *TemplateInfo) ResourceInfo {
	tmpl := tmplInfo.Template
	gvk := tmpl.GroupVersionKind()
	info := ResourceInfo{
		Ordinal:   tmplInfo.Ordinal,
		Group:     gvk.Group,
		Version:   gvk.Version,
		Kind:      gvk.Kind,
		Namespace: tmpl.GetNamespace(),
		Name:      tmpl.GetName(),
	}
	return info
}

func GetTemplatesInfosOfEdgeApp(edgeApp *appsv1alpha1.EdgeApplication, yamlSerializer runtime.Serializer) ([]*TemplateInfo, error) {
	tmplInfos := []*TemplateInfo{}
	errs := []error{}
	for index, manifest := range edgeApp.Spec.WorkloadTemplate.Manifests {
		obj, err := DecodeTemplate(yamlSerializer, manifest.Raw)
		if err != nil {
			klog.Errorf("failed to decode manifest %d of edgeapp %s/%s, %d bytes, %v",
				index, edgeApp.Namespace, edgeApp.Name, len(manifest.Raw), err)
			errs = append(errs, err)
			continue
		}
		tmplInfos = append(tmplInfos, &TemplateInfo{Ordinal: index, Template: obj})
	}
	return tmplInfos, errors.NewAggregate(errs)
}

// DecodeTemplate decodes a template. Its error does not contain the document,
// which may hold a Secret; the errors of the serializer may.
func DecodeTemplate(serializer runtime.Serializer, data []byte) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	_, _, err := serializer.Decode(data, nil, obj)
	switch {
	case runtime.IsMissingKind(err):
		return nil, runtime.NewMissingKindErr("<redacted>")
	case runtime.IsMissingVersion(err):
		return nil, runtime.NewMissingVersionErr("<redacted>")
	case err != nil:
		return nil, err
	}
	return obj, nil
}

func IsInitStatus(status *appsv1alpha1.ManifestStatus) bool {
	identifier := status.Identifier
	return identifier.Group == "" &&
		identifier.Version == "" &&
		identifier.Kind == "" &&
		identifier.Resource == "" &&
		identifier.Namespace == "" &&
		identifier.Name == ""
}

func IsIdentifierSameAsResourceInfo(identifier appsv1alpha1.ResourceIdentifier, info ResourceInfo) bool {
	return identifier.Group == info.Group &&
		identifier.Version == info.Version &&
		identifier.Kind == info.Kind &&
		identifier.Namespace == info.Namespace &&
		identifier.Name == info.Name
}
