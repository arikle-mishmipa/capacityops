/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"fmt"
	"math"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
)

// Default HPA scale-up rules (k8s.io/kubernetes pkg/apis/autoscaling/v2/defaults.go, v1.37).
var defaultScaleUpPolicies = []autoscalingv2.HPAScalingPolicy{
	{Type: autoscalingv2.PodsScalingPolicy, Value: 4, PeriodSeconds: 15},
	{Type: autoscalingv2.PercentScalingPolicy, Value: 100, PeriodSeconds: 15},
}

// scaleUpDisabled reports whether the HPA's scale-up is disabled by policy.
func scaleUpDisabled(h *HPA) bool {
	return h.BehaviorSet && h.ScaleUp != nil && h.ScaleUp.SelectPolicy != nil &&
		*h.ScaleUp.SelectPolicy == autoscalingv2.DisabledPolicySelect
}

// nextScaleUpLimit mirrors the HPA controller's scale-up rate limit for one
// evaluation (pkg/controller/podautoscaler/horizontal.go, v1.37), assuming no
// scale events in the current period, which gives the largest step:
//   - without spec.behavior: max(2 x current, 4)            (calculateScaleUpLimit)
//   - with spec.behavior:    selectPolicy over the policies (calculateScaleUpLimitWithScalingRules)
//     Pods:    current + value
//     Percent: ceil(current x (1 + value/100)), in float64 exactly like the controller
//
// The result is an absolute replica count, never below current.
func nextScaleUpLimit(current int32, h *HPA) int32 {
	if !h.BehaviorSet {
		return int32(math.Max(2*float64(current), 4))
	}
	policies := defaultScaleUpPolicies
	selectPolicy := autoscalingv2.MaxChangePolicySelect
	if h.ScaleUp != nil {
		if h.ScaleUp.Policies != nil {
			policies = h.ScaleUp.Policies
		}
		if h.ScaleUp.SelectPolicy != nil {
			selectPolicy = *h.ScaleUp.SelectPolicy
		}
	}
	if selectPolicy == autoscalingv2.DisabledPolicySelect {
		return current
	}
	result := int32(math.MinInt32)
	pick := func(a, b int32) int32 { return max(a, b) }
	if selectPolicy == autoscalingv2.MinChangePolicySelect {
		result = math.MaxInt32
		pick = func(a, b int32) int32 { return min(a, b) }
	}
	for _, p := range policies {
		var proposed int32
		switch p.Type {
		case autoscalingv2.PodsScalingPolicy:
			proposed = current + p.Value
		case autoscalingv2.PercentScalingPolicy:
			proposed = int32(math.Ceil(float64(current) * (1 + float64(p.Value)/100)))
		default:
			continue
		}
		result = pick(result, proposed)
	}
	if len(policies) == 0 || result < current {
		return current
	}
	return result
}

// protectedPods returns how many extra production pods the policy protects for
// one HPA-managed workload at its current size, and an explanation.
func protectedPods(p Protection, current int32, h *HPA) (int32, string) {
	if h == nil {
		return 0, "no HPA: fixed size"
	}
	minR := max(h.MinReplicas, 1)
	maxR := h.MaxReplicas
	if current <= 0 {
		return 0, "scaled to zero: the HPA does not scale it up"
	}
	// Below minReplicas the HPA rescales to minReplicas at once, even with
	// scale-up disabled.
	floor := max(0, minR-current)
	if scaleUpDisabled(h) {
		return floor, fmt.Sprintf("scale-up disabled by behavior; only growth to minReplicas (%d) is possible", minR)
	}
	room := max(0, maxR-current)
	var pods int32
	var note string
	switch p.Mode {
	case ProtectionNone:
		return floor, "protection disabled by policy"
	case ProtectionMaxReplicas:
		pods, note = room, fmt.Sprintf("growth from %d to maxReplicas %d", current, maxR)
	case ProtectionFixedReplicas:
		pods, note = min(p.Replicas, room), fmt.Sprintf("%d extra replicas, capped at maxReplicas %d", p.Replicas, maxR)
	case ProtectionPercentage:
		step := int32((int64(current)*int64(p.Percentage) + 99) / 100)
		pods, note = min(step, room), fmt.Sprintf("%d%% of %d replicas, capped at maxReplicas %d", p.Percentage, current, maxR)
	default: // NextScaleUp
		limit := min(max(nextScaleUpLimit(current, h), minR), maxR)
		pods = max(0, limit-current)
		note = fmt.Sprintf("next scale-up step from %d to %d (maxReplicas %d); limited protection, not growth to maxReplicas",
			current, limit, maxR)
	}
	return max(pods, floor), note
}
