/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"slices"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// Pure converters from API objects to engine input. They do not call the API.

// FromResourceQuota converts a ResourceQuota into a constraint domain covering
// its own namespace.
//
// Admission compares against status.hard, which the quota controller copies
// from spec.hard asynchronously. The engine uses the lower of the two for each
// resource: an increase counts only once admission sees it, and a decrease
// counts at once. A limit present in spec but not yet in status is Unsynced:
// admission ignores it until the controller syncs it (verified against the
// v1.37 admission code and in envtest), but its usage is unknown, so the
// engine reports Unknown rather than approve against a limit about to apply.
func FromResourceQuota(q *corev1.ResourceQuota) Constraint {
	c := Constraint{
		Kind: "ResourceQuota", Namespace: q.Namespace, Name: q.Name,
		Namespaces:    []string{q.Namespace},
		Hard:          corev1.ResourceList{},
		Used:          cloneList(q.Status.Used),
		Scopes:        slices.Clone(q.Spec.Scopes),
		ScopeSelector: q.Spec.ScopeSelector.DeepCopy(),
	}
	for n, v := range q.Status.Hard {
		c.Hard[n] = v.DeepCopy()
	}
	for _, n := range sortedNames(q.Spec.Hard) {
		v := q.Spec.Hard[n]
		cur, ok := c.Hard[n]
		if !ok {
			c.Unsynced = append(c.Unsynced, n)
			continue
		}
		if v.Cmp(cur) < 0 {
			c.Hard[n] = v.DeepCopy()
		}
	}
	return c
}

// FromHPA converts an autoscaling/v2 HPA.
func FromHPA(h *autoscalingv2.HorizontalPodAutoscaler) *HPA {
	if h == nil {
		return nil
	}
	out := &HPA{Name: h.Name, MinReplicas: 1, MaxReplicas: h.Spec.MaxReplicas}
	if h.Spec.MinReplicas != nil {
		out.MinReplicas = *h.Spec.MinReplicas
	}
	if h.Spec.Behavior != nil {
		out.BehaviorSet = true
		out.ScaleUp = h.Spec.Behavior.ScaleUp.DeepCopy()
	}
	return out
}

// RuntimeClassOverheads maps RuntimeClass names to their pod overhead.
func RuntimeClassOverheads(rcs []nodev1.RuntimeClass) map[string]corev1.ResourceList {
	out := map[string]corev1.ResourceList{}
	for _, rc := range rcs {
		if rc.Overhead != nil {
			out[rc.Name] = cloneList(rc.Overhead.PodFixed)
		} else {
			out[rc.Name] = nil
		}
	}
	return out
}

// FlaggerStartReplicas mirrors Flagger v1.45.0 ScaleFromZero for the canary
// target (measured in E8 and E13):
//  1. the target's spec.replicas if it is set and > 0;
//  2. else, without an autoscaler, the primary's replicas;
//  3. else the HPA's minReplicas if > 1, otherwise 1.
func FlaggerStartReplicas(targetReplicas *int32, primaryReplicas int32, hpa *HPA) int32 {
	if targetReplicas != nil && *targetReplicas > 0 {
		return *targetReplicas
	}
	if hpa == nil {
		return max(primaryReplicas, 1)
	}
	return max(hpa.MinReplicas, 1)
}

// PolicyFromSpec converts a (defaulted) CapacityPolicy spec. Unset toggles
// take the CRD defaults.
func PolicyFromSpec(s capacityv1alpha1.CapacityPolicySpec) Policy {
	on := func(b *bool) bool { return b == nil || *b }
	p := Policy{
		CPU: on(s.Resources.CPU), Memory: on(s.Resources.Memory), EphemeralStorage: on(s.Resources.EphemeralStorage),
		Pods: on(s.Resources.Pods), Limits: on(s.Resources.Limits),
		Protection:       Protection{Mode: ProtectionMode(s.HPAProtection.Mode)},
		ReservePromotion: on(s.Promotion.Reserve),
	}
	if p.Protection.Mode == "" {
		p.Protection.Mode = ProtectionNextScaleUp
	}
	if s.HPAProtection.Replicas != nil {
		p.Protection.Replicas = *s.HPAProtection.Replicas
	}
	if s.HPAProtection.Percentage != nil {
		p.Protection.Percentage = *s.HPAProtection.Percentage
	}
	return p
}
