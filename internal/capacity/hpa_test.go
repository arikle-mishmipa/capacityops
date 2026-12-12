/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"testing"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
)

func sel(s autoscalingv2.ScalingPolicySelect) *autoscalingv2.ScalingPolicySelect { return new(s) }

func pol(t autoscalingv2.HPAScalingPolicyType, v int32) autoscalingv2.HPAScalingPolicy {
	return autoscalingv2.HPAScalingPolicy{Type: t, Value: v, PeriodSeconds: 15}
}

// Expected values are the HPA controller's (pkg/controller/podautoscaler, v1.37).
func TestNextScaleUpLimit(t *testing.T) {
	pods, pct := autoscalingv2.PodsScalingPolicy, autoscalingv2.PercentScalingPolicy
	cases := []struct {
		name    string
		current int32
		hpa     HPA
		want    int32
	}{
		{"no behavior, small: minimum 4", 1, HPA{}, 4},
		{"no behavior: doubles", 5, HPA{}, 10},
		{"behavior set, defaults: max(current+4, 2x)", 2, HPA{BehaviorSet: true}, 6},
		{"behavior set, defaults, large: 2x wins", 10, HPA{BehaviorSet: true}, 20},
		{"Pods policy", 3, HPA{BehaviorSet: true, ScaleUp: &autoscalingv2.HPAScalingRules{
			Policies: []autoscalingv2.HPAScalingPolicy{pol(pods, 2)}}}, 5},
		{"Percent policy 10% of 10", 10, HPA{BehaviorSet: true,
			ScaleUp: &autoscalingv2.HPAScalingRules{Policies: []autoscalingv2.HPAScalingPolicy{pol(pct, 10)}}}, 11},
		// Exact arithmetic gives 25 x 1.12 = 28, but float64 gives 28.000000000000004
		// and the controller's Ceil returns 29. The engine must match the controller.
		{"Percent policy uses the controller's float arithmetic", 25, HPA{BehaviorSet: true,
			ScaleUp: &autoscalingv2.HPAScalingRules{Policies: []autoscalingv2.HPAScalingPolicy{pol(pct, 12)}}}, 29},
		{"Percent policy 15% of 10 = 11.5 -> 12", 10, HPA{BehaviorSet: true,
			ScaleUp: &autoscalingv2.HPAScalingRules{Policies: []autoscalingv2.HPAScalingPolicy{pol(pct, 15)}}}, 12},
		{"Max selects the larger", 10, HPA{BehaviorSet: true, ScaleUp: &autoscalingv2.HPAScalingRules{
			Policies: []autoscalingv2.HPAScalingPolicy{pol(pods, 1), pol(pct, 50)}}}, 15},
		{"Min selects the smaller", 10, HPA{BehaviorSet: true, ScaleUp: &autoscalingv2.HPAScalingRules{
			SelectPolicy: sel(autoscalingv2.MinChangePolicySelect),
			Policies:     []autoscalingv2.HPAScalingPolicy{pol(pods, 1), pol(pct, 50)}}}, 11},
		{"Disabled keeps current", 10, HPA{BehaviorSet: true, ScaleUp: &autoscalingv2.HPAScalingRules{
			SelectPolicy: sel(autoscalingv2.DisabledPolicySelect)}}, 10},
		{"empty policy list keeps current", 10, HPA{BehaviorSet: true, ScaleUp: &autoscalingv2.HPAScalingRules{
			Policies: []autoscalingv2.HPAScalingPolicy{}}}, 10},
		{"scaleUp set with nil policies uses defaults", 2, HPA{BehaviorSet: true,
			ScaleUp: &autoscalingv2.HPAScalingRules{SelectPolicy: sel(autoscalingv2.MaxChangePolicySelect)}}, 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextScaleUpLimit(tc.current, &tc.hpa); got != tc.want {
				t.Errorf("nextScaleUpLimit(%d) = %d, want %d", tc.current, got, tc.want)
			}
		})
	}
}

func TestProtectedPods(t *testing.T) {
	plain := &HPA{Name: "h", MinReplicas: 2, MaxReplicas: 10}
	disabled := &HPA{Name: "h", MinReplicas: 4, MaxReplicas: 10, BehaviorSet: true,
		ScaleUp: &autoscalingv2.HPAScalingRules{SelectPolicy: sel(autoscalingv2.DisabledPolicySelect)}}
	next := Protection{Mode: ProtectionNextScaleUp}
	cases := []struct {
		name    string
		p       Protection
		current int32
		hpa     *HPA
		want    int32
	}{
		{"no HPA", next, 3, nil, 0},
		{"NextScaleUp: 2 -> 4", next, 2, plain, 2},
		{"NextScaleUp: 4 -> 8", next, 4, plain, 4},
		{"NextScaleUp capped at maxReplicas", next, 7, plain, 3},
		{"NextScaleUp at maxReplicas", next, 10, plain, 0},
		{"above maxReplicas", next, 12, plain, 0},
		{"below minReplicas: at least the gap", Protection{Mode: ProtectionNone}, 1, plain, 1},
		{"scaled to zero", next, 0, plain, 0},
		{"scale-up disabled", next, 4, disabled, 0},
		{"scale-up disabled below min still grows to min", next, 2, disabled, 2},
		{"None", Protection{Mode: ProtectionNone}, 2, plain, 0},
		{"MaxReplicas", Protection{Mode: ProtectionMaxReplicas}, 2, plain, 8},
		{"MaxReplicas with disabled scale-up", Protection{Mode: ProtectionMaxReplicas}, 4, disabled, 0},
		{"FixedReplicas", Protection{Mode: ProtectionFixedReplicas, Replicas: 3}, 2, plain, 3},
		{"FixedReplicas capped", Protection{Mode: ProtectionFixedReplicas, Replicas: 30}, 2, plain, 8},
		{"Percentage rounds up", Protection{Mode: ProtectionPercentage, Percentage: 25}, 3, plain, 1},
		{"Percentage 50% of 4", Protection{Mode: ProtectionPercentage, Percentage: 50}, 4, plain, 2},
		{"Percentage capped", Protection{Mode: ProtectionPercentage, Percentage: 1000}, 4, plain, 6},
		{"minReplicas 0 treated as 1", next, 1, &HPA{MaxReplicas: 3}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, note := protectedPods(tc.p, tc.current, tc.hpa)
			if got != tc.want {
				t.Errorf("protectedPods = %d, want %d (%s)", got, tc.want, note)
			}
			if note == "" {
				t.Error("every result needs an explanation")
			}
		})
	}
}
