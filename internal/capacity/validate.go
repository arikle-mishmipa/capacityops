/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"fmt"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
)

// validate rejects incomplete or impossible input. Any finding makes the
// decision Unknown (fail closed): the engine never approves what it could not
// read correctly.
func validate(in Input) []Finding {
	var fs []Finding
	bad := func(code, format string, args ...any) {
		fs = append(fs, Finding{Kind: FindingInvalid, Code: code, Message: fmt.Sprintf(format, args...)})
	}
	rel := in.Release
	if rel.Namespace == "" {
		bad("MissingNamespace", "release namespace is empty")
	}
	switch rel.Strategy {
	case StrategyBlueGreen:
		if rel.CandidateReplicas < 1 {
			bad("InvalidReplicas", "BlueGreen candidate replicas must be at least 1, got %d", rel.CandidateReplicas)
		}
	case StrategyRollingUpdate:
	default:
		bad("InvalidStrategy", "unknown strategy %q", rel.Strategy)
	}
	if rel.BaselineReplicas < 0 || rel.ExistingCandidatePods < 0 || rel.ExistingPromotedPods < 0 {
		bad("InvalidReplicas", "replica and pod counts must not be negative")
	}
	if len(rel.Workload.Template.Spec.Containers) == 0 {
		bad("MissingContainers", "the release pod template has no containers")
	}
	checkTemplate := func(what string, t *corev1.PodTemplateSpec) {
		if t == nil {
			return
		}
		spec := t.Spec.DeepCopy()
		forEachContainer(spec, func(c *corev1.Container) {
			checkList(&fs, fmt.Sprintf("%s container %q requests", what, c.Name), c.Resources.Requests)
			checkList(&fs, fmt.Sprintf("%s container %q limits", what, c.Name), c.Resources.Limits)
		})
		checkList(&fs, what+" overhead", spec.Overhead)
	}
	checkTemplate("release", &rel.Workload.Template)
	checkTemplate("baseline", rel.Baseline)
	checkHPA(&fs, rel.BaselineHPA)
	checkHPA(&fs, rel.CandidateHPA)

	switch in.Policy.Protection.Mode {
	case ProtectionNone, ProtectionNextScaleUp, ProtectionMaxReplicas:
	case ProtectionFixedReplicas:
		if in.Policy.Protection.Replicas < 1 {
			bad("InvalidPolicy", "FixedReplicas protection needs replicas >= 1")
		}
	case ProtectionPercentage:
		if in.Policy.Protection.Percentage < 1 || in.Policy.Protection.Percentage > 1000 {
			bad("InvalidPolicy", "Percentage protection needs 1..1000, got %d", in.Policy.Protection.Percentage)
		}
	default:
		bad("InvalidPolicy", "unknown protection mode %q", in.Policy.Protection.Mode)
	}

	for _, c := range in.Constraints {
		if c.Kind == "" || c.Name == "" {
			bad("InvalidConstraint", "constraint without kind or name")
		}
		checkList(&fs, c.ID()+" hard", c.Hard)
		checkList(&fs, c.ID()+" used", c.Used)
	}
	for ns, lrs := range in.LimitRanges {
		for _, lr := range lrs {
			for _, item := range lr.Spec.Limits {
				for _, l := range []corev1.ResourceList{item.Min, item.Max, item.Default, item.DefaultRequest,
					item.MaxLimitRequestRatio} {
					checkList(&fs, fmt.Sprintf("LimitRange %s/%s", ns, lr.Name), l)
				}
			}
		}
	}
	for name, oh := range in.RuntimeClasses {
		checkList(&fs, "RuntimeClass "+name+" overhead", oh)
	}
	for _, w := range in.Protected {
		if w.Namespace == "" || w.CurrentReplicas < 0 {
			bad("InvalidWorkload", "protected workload %q needs a namespace and a non-negative replica count", w.Name)
		}
		checkTemplate("protected workload "+w.Name, &w.Template)
		checkHPA(&fs, w.HPA)
	}
	for _, r := range in.Reservations {
		if r.Namespace == "" {
			bad("InvalidReservation", "reservation %q has no namespace", r.Owner)
		}
		checkList(&fs, "reservation "+r.Owner, r.Outstanding)
	}
	return fs
}

func checkList(fs *[]Finding, what string, l corev1.ResourceList) {
	for _, n := range sortedNames(l) {
		if q := l[n]; q.Sign() < 0 {
			*fs = append(*fs, Finding{Kind: FindingInvalid, Code: "NegativeQuantity",
				Message: fmt.Sprintf("%s: %s is negative (%s)", what, n, q.String())})
		}
	}
}

func checkHPA(fs *[]Finding, h *HPA) {
	if h == nil {
		return
	}
	if h.MaxReplicas < 1 || h.MinReplicas < 0 || h.MinReplicas > h.MaxReplicas {
		*fs = append(*fs, Finding{Kind: FindingInvalid, Code: "InvalidHPA",
			Message: fmt.Sprintf("HPA %q: need 0 <= minReplicas (%d) <= maxReplicas (%d) and maxReplicas >= 1",
				h.Name, h.MinReplicas, h.MaxReplicas)})
	}
	if h.ScaleUp != nil {
		for _, p := range h.ScaleUp.Policies {
			if p.Value < 1 || (p.Type != autoscalingv2.PodsScalingPolicy && p.Type != autoscalingv2.PercentScalingPolicy) {
				*fs = append(*fs, Finding{Kind: FindingInvalid, Code: "InvalidHPA",
					Message: fmt.Sprintf("HPA %q: invalid scale-up policy %s/%d", h.Name, p.Type, p.Value)})
			}
		}
	}
}
