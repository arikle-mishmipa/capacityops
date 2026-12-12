/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const ns = "team-a"

// rl builds a ResourceList from name/value pairs.
func rl(kv ...string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return out
}

func ctr(name string, req, lim corev1.ResourceList) corev1.Container {
	return corev1.Container{Name: name, Image: "app:1", Resources: corev1.ResourceRequirements{Requests: req, Limits: lim}}
}

func tmplOf(containers ...corev1.Container) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "podinfo"}},
		Spec:       corev1.PodSpec{Containers: containers},
	}
}

// app is a podinfo-like template: 100m CPU, 64Mi memory, 10Mi ephemeral storage.
func app() corev1.PodTemplateSpec {
	return tmplOf(ctr("app", rl("cpu", "100m", "memory", "64Mi", "ephemeral-storage", "10Mi"),
		rl("cpu", "200m", "memory", "128Mi", "ephemeral-storage", "20Mi")))
}

// quota returns a synced ResourceQuota constraint (status.hard == spec.hard).
func quota(name string, hard, used corev1.ResourceList) Constraint {
	q := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       corev1.ResourceQuotaSpec{Hard: hard},
		Status:     corev1.ResourceQuotaStatus{Hard: hard, Used: used},
	}
	return FromResourceQuota(q)
}

// baseInput: BlueGreen release of 2 Green pods; production has 2 pods of the
// same template and no HPA. Required = G + S = 4 pods = 400m CPU.
func baseInput() Input {
	b := app()
	return Input{
		Policy: DefaultPolicy(),
		Release: Release{
			Namespace: ns, Name: "podinfo", Strategy: StrategyBlueGreen,
			Workload:          WorkloadSpec{Template: app()},
			CandidateReplicas: 2,
			Baseline:          &b, BaselineName: "podinfo-primary", BaselineReplicas: 2,
		},
	}
}

func q(s string) resource.Quantity { return resource.MustParse(s) }

func eqQ(t *testing.T, what string, got resource.Quantity, want string) {
	t.Helper()
	if got.Cmp(resource.MustParse(want)) != 0 {
		t.Errorf("%s = %s, want %s", what, got.String(), want)
	}
}

func find(res Result, domain string, r corev1.ResourceName) *ConstraintResult {
	for i := range res.Constraints {
		if res.Constraints[i].Domain == domain && res.Constraints[i].Resource == r {
			return &res.Constraints[i]
		}
	}
	return nil
}

func hasFinding(res Result, code string) bool {
	for _, f := range res.Findings {
		if f.Code == code {
			return true
		}
	}
	return false
}

func int32p(v int32) *int32 { return new(v) }
func int64p(v int64) *int64 { return new(v) }
