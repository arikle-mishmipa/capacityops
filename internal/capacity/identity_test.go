/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"regexp"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

var identityPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`) // same pattern as the CRD

func TestRevisionIdentityDeterministic(t *testing.T) {
	base := WorkloadSpec{Template: app(), TrackedConfigs: []TrackedConfig{
		{Kind: "ConfigMap", Name: "a", Digest: "1"}, {Kind: "Secret", Name: "b", Digest: "2"}}}
	id := RevisionIdentity(base)
	if !identityPattern.MatchString(id) {
		t.Fatalf("identity %q does not match the CRD pattern", id)
	}

	same := map[string]func(w *WorkloadSpec){
		"equal quantity in another form": func(w *WorkloadSpec) {
			w.Template.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("0.1")
		},
		"pod-template-hash label": func(w *WorkloadSpec) {
			w.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] = "abc123"
		},
		"creationTimestamp": func(w *WorkloadSpec) {
			w.Template.CreationTimestamp = metav1.Now()
		},
		"tracked config order": func(w *WorkloadSpec) {
			w.TrackedConfigs[0], w.TrackedConfigs[1] = w.TrackedConfigs[1], w.TrackedConfigs[0]
		},
	}
	for name, mut := range same {
		t.Run("unchanged by "+name, func(t *testing.T) {
			w := clone(base)
			mut(&w)
			if got := RevisionIdentity(w); got != id {
				t.Errorf("identity changed: %s != %s", got, id)
			}
		})
	}

	diff := map[string]func(w *WorkloadSpec){
		"image": func(w *WorkloadSpec) { w.Template.Spec.Containers[0].Image = "app:2" },
		"cpu request": func(w *WorkloadSpec) {
			w.Template.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = q("101m")
		},
		"env":            func(w *WorkloadSpec) { w.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "X", Value: "1"}} },
		"label":          func(w *WorkloadSpec) { w.Template.Labels["version"] = "2" },
		"annotation":     func(w *WorkloadSpec) { w.Template.Annotations = map[string]string{"a": "b"} },
		"config content": func(w *WorkloadSpec) { w.TrackedConfigs[0].Digest = "changed" },
		"config added": func(w *WorkloadSpec) {
			w.TrackedConfigs = append(w.TrackedConfigs, TrackedConfig{Kind: "ConfigMap", Name: "c", Digest: "3"})
		},
		"replicas set": func(w *WorkloadSpec) { w.ReplicasSet = true },
		"strategy": func(w *WorkloadSpec) {
			s := intstr.FromString("50%")
			w.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{MaxSurge: &s}}
		},
		"runtime class": func(w *WorkloadSpec) { rc := "kata"; w.Template.Spec.RuntimeClassName = &rc },
	}
	for name, mut := range diff {
		t.Run("changed by "+name, func(t *testing.T) {
			w := clone(base)
			mut(&w)
			if got := RevisionIdentity(w); got == id {
				t.Error("identity did not change")
			}
		})
	}

	t.Run("input not mutated", func(t *testing.T) {
		w := clone(base)
		w.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] = "abc"
		w.TrackedConfigs[0], w.TrackedConfigs[1] = w.TrackedConfigs[1], w.TrackedConfigs[0]
		_ = RevisionIdentity(w)
		if w.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] != "abc" || w.TrackedConfigs[0].Name != "b" {
			t.Error("RevisionIdentity modified its input")
		}
	})
}

func clone(w WorkloadSpec) WorkloadSpec {
	out := w
	out.Template = *w.Template.DeepCopy()
	out.TrackedConfigs = append([]TrackedConfig(nil), w.TrackedConfigs...)
	return out
}
