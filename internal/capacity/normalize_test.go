/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"slices"
	"testing"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

func TestFromResourceQuota(t *testing.T) {
	rq := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: "compute", Namespace: ns},
		Spec: corev1.ResourceQuotaSpec{
			// cpu raised (not yet synced), memory lowered, pods new.
			Hard:   rl("requests.cpu", "4", "requests.memory", "1Gi", "pods", "10"),
			Scopes: []corev1.ResourceQuotaScope{corev1.ResourceQuotaScopeNotBestEffort},
		},
		Status: corev1.ResourceQuotaStatus{
			Hard: rl("requests.cpu", "2", "requests.memory", "2Gi"),
			Used: rl("requests.cpu", "1", "requests.memory", "512Mi"),
		},
	}
	c := FromResourceQuota(rq)
	if c.ID() != "ResourceQuota/team-a/compute" || !slices.Equal(c.Namespaces, []string{ns}) {
		t.Fatalf("identity: %s %v", c.ID(), c.Namespaces)
	}
	eqQ(t, "raised limit counts only once admission sees it", c.Hard["requests.cpu"], "2")
	eqQ(t, "lowered limit counts at once", c.Hard["requests.memory"], "1Gi")
	if !slices.Equal(c.Unsynced, []corev1.ResourceName{"pods"}) {
		t.Errorf("unsynced = %v", c.Unsynced)
	}
	if len(c.Scopes) != 1 {
		t.Errorf("scopes = %v", c.Scopes)
	}
	c.Used["requests.cpu"] = q("9")
	if v := rq.Status.Used["requests.cpu"]; v.Cmp(q("1")) != 0 {
		t.Error("FromResourceQuota must copy, not alias, the quota status")
	}
}

func TestFromHPA(t *testing.T) {
	if FromHPA(nil) != nil {
		t.Fatal("nil HPA")
	}
	h := FromHPA(&autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "h"},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 5}})
	if h.MinReplicas != 1 || h.MaxReplicas != 5 || h.BehaviorSet {
		t.Errorf("defaults: %+v", h)
	}
	h = FromHPA(&autoscalingv2.HorizontalPodAutoscaler{Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
		MinReplicas: int32p(3), MaxReplicas: 9, Behavior: &autoscalingv2.HorizontalPodAutoscalerBehavior{}}})
	if h.MinReplicas != 3 || !h.BehaviorSet || h.ScaleUp != nil {
		t.Errorf("behavior: %+v", h)
	}
}

func TestRuntimeClassOverheads(t *testing.T) {
	m := RuntimeClassOverheads([]nodev1.RuntimeClass{
		{ObjectMeta: metav1.ObjectMeta{Name: "kata"}, Overhead: &nodev1.Overhead{PodFixed: rl("cpu", "250m")}},
		{ObjectMeta: metav1.ObjectMeta{Name: "runc"}},
	})
	if _, ok := m["runc"]; !ok {
		t.Error("a class without overhead must still exist (else admission would reject)")
	}
	eqQ(t, "kata", m["kata"]["cpu"], "250m")
}

// Measured Flagger v1.45.0 behaviour (Phase 1, E8 and E13).
func TestFlaggerStartReplicas(t *testing.T) {
	hpa := &HPA{MinReplicas: 3, MaxReplicas: 9}
	cases := []struct {
		name    string
		target  *int32
		primary int32
		hpa     *HPA
		want    int32
	}{
		{"target replicas set", int32p(4), 2, hpa, 4},
		{"target replicas zero, no HPA", int32p(0), 5, nil, 5},
		{"no target replicas, no HPA: primary", nil, 5, nil, 5},
		{"no HPA, primary at zero", nil, 0, nil, 1},
		{"HPA minReplicas", nil, 5, hpa, 3},
		{"HPA minReplicas 1", nil, 5, &HPA{MinReplicas: 1, MaxReplicas: 3}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FlaggerStartReplicas(tc.target, tc.primary, tc.hpa); got != tc.want {
				t.Errorf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPolicyFromSpec(t *testing.T) {
	if got := PolicyFromSpec(capacityv1alpha1.CapacityPolicySpec{}); got != DefaultPolicy() {
		t.Errorf("empty spec = %+v, want defaults", got)
	}
	off := false
	got := PolicyFromSpec(capacityv1alpha1.CapacityPolicySpec{
		Resources:     capacityv1alpha1.ResourceValidation{Limits: &off, EphemeralStorage: &off},
		HPAProtection: capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionFixedReplicas, Replicas: int32p(3)},
		Promotion:     capacityv1alpha1.PromotionPolicy{Reserve: &off},
	})
	want := Policy{CPU: true, Memory: true, Pods: true, Protection: Protection{Mode: ProtectionFixedReplicas, Replicas: 3}}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	got = PolicyFromSpec(capacityv1alpha1.CapacityPolicySpec{
		HPAProtection: capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionPercentage, Percentage: int32p(25)}})
	if got.Protection != (Protection{Mode: ProtectionPercentage, Percentage: 25}) {
		t.Errorf("percentage: %+v", got.Protection)
	}
}
