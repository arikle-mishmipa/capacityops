/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
)

var autoscalingHPARules0 = autoscalingv2.HPAScalingRules{Policies: []autoscalingv2.HPAScalingPolicy{
	{Type: autoscalingv2.PodsScalingPolicy, Value: 0, PeriodSeconds: 15}}}

// The base release (helpers_test.go) charges per pod: requests.cpu 100m,
// limits.cpu 200m, requests.memory 64Mi, limits.memory 128Mi,
// requests.ephemeral-storage 10Mi, pods 1. With 2 Green and 2 production pods
// the promotion peak G+S is 4 pods: 400m CPU, 256Mi memory, 40Mi storage.

func TestEvaluateDimensions(t *testing.T) {
	cases := []struct {
		name     string
		hard     corev1.ResourceList
		used     corev1.ResourceList
		decision Decision
		reason   ReasonCode
		limiting corev1.ResourceName
	}{
		{"sufficient quota (AT1, T01)", rl("requests.cpu", "1", "requests.memory", "1Gi", "pods", "10"),
			rl("requests.cpu", "200m", "requests.memory", "128Mi", "pods", "1"),
			DecisionFits, ReasonCapacityAvailable, "requests.cpu"},
		{"exact boundary fits", rl("requests.cpu", "600m"), rl("requests.cpu", "200m"),
			DecisionFits, ReasonCapacityAvailable, "requests.cpu"},
		{"one millicore short (AT2, T02)", rl("requests.cpu", "600m"), rl("requests.cpu", "201m"),
			DecisionInsufficient, ReasonInsufficientQuota, "requests.cpu"},
		{"zero available", rl("requests.cpu", "1"), rl("requests.cpu", "1"),
			DecisionInsufficient, ReasonInsufficientQuota, "requests.cpu"},
		{"over-used quota", rl("requests.cpu", "1"), rl("requests.cpu", "2"),
			DecisionInsufficient, ReasonInsufficientQuota, "requests.cpu"},
		{"insufficient memory (AT3, T03)", rl("requests.memory", "512Mi"), rl("requests.memory", "300Mi"),
			DecisionInsufficient, ReasonInsufficientQuota, "requests.memory"},
		{"plain cpu name equals requests.cpu", rl("cpu", "300m"), rl("cpu", "0"),
			DecisionInsufficient, ReasonInsufficientQuota, "cpu"},
		{"limits.cpu", rl("limits.cpu", "1"), rl("limits.cpu", "300m"),
			DecisionInsufficient, ReasonInsufficientQuota, "limits.cpu"},
		{"limits.memory fits", rl("limits.memory", "1Gi"), rl("limits.memory", "512Mi"),
			DecisionFits, ReasonCapacityAvailable, "limits.memory"},
		{"ephemeral storage", rl("requests.ephemeral-storage", "100Mi"), rl("requests.ephemeral-storage", "70Mi"),
			DecisionInsufficient, ReasonInsufficientQuota, "requests.ephemeral-storage"},
		{"pod count exhausted (AT4)", rl("pods", "10"), rl("pods", "7"),
			DecisionInsufficient, ReasonInsufficientQuota, "pods"},
		{"count/pods", rl("count/pods", "5"), rl("count/pods", "1"),
			DecisionFits, ReasonCapacityAvailable, "count/pods"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			in.Constraints = []Constraint{quota("compute", tc.hard, tc.used)}
			res := Evaluate(in)
			if res.Decision != tc.decision || res.Reason != tc.reason {
				t.Fatalf("decision = %s/%s, want %s/%s: %s", res.Decision, res.Reason, tc.decision, tc.reason, res.Message)
			}
			if res.Limiting == nil || res.Limiting.Resource != tc.limiting {
				t.Errorf("limiting = %+v, want %s", res.Limiting, tc.limiting)
			}
			if res.Decision == DecisionInsufficient && !strings.Contains(res.Message, string(tc.limiting)) {
				t.Errorf("message %q does not name %s", res.Message, tc.limiting)
			}
		})
	}
}

func TestEvaluateStructuredResult(t *testing.T) {
	in := baseInput()
	in.Constraints = []Constraint{quota("compute", rl("requests.cpu", "1"), rl("requests.cpu", "300m"))}
	res := Evaluate(in)
	cr := find(res, "ResourceQuota/team-a/compute", "requests.cpu")
	if cr == nil || cr.Status != StatusEvaluated {
		t.Fatalf("missing evaluated entry: %+v", res.Constraints)
	}
	eqQ(t, "hard", cr.Hard, "1")
	eqQ(t, "used", cr.Used, "300m")
	eqQ(t, "required", cr.Required, "400m")
	eqQ(t, "remaining", cr.Remaining, "300m")
	eqQ(t, "headroom", cr.Headroom, "0")
	eqQ(t, "available", res.Available["requests.cpu"], "700m")
	eqQ(t, "required total", res.Required["requests.cpu"], "400m")
	eqQ(t, "required pods", res.Required["pods"], "4")
	eqQ(t, "candidate pod", res.CandidatePod["requests.cpu"], "100m")
	if res.CandidateReplicas != 2 {
		t.Errorf("candidate replicas = %d", res.CandidateReplicas)
	}
	if !identityPattern.MatchString(res.Identity.Revision) || !identityPattern.MatchString(res.Identity.DemandDigest) {
		t.Errorf("identity not set: %+v", res.Identity)
	}
	for _, code := range []string{codeQuotaOnly, codeNoMutatingWebhooks, codeTerminatingCharged, codeRollbackInterrupted} {
		if !hasFinding(res, code) {
			t.Errorf("missing standard assumption %s", code)
		}
	}
	if !strings.Contains(res.Message, "tightest") {
		t.Errorf("message %q should name the tightest constraint", res.Message)
	}
}

func TestEvaluateStages(t *testing.T) {
	t.Run("BlueGreen", func(t *testing.T) {
		res := Evaluate(baseInput())
		want := map[StageName]string{StageCandidate: "200m", StageValidation: "200m", StagePromotion: "400m",
			StageRollback: "400m", StageCleanup: "400m"}
		if len(res.Stages) != len(want) {
			t.Fatalf("stages = %d, want %d", len(res.Stages), len(want))
		}
		for _, s := range res.Stages {
			eqQ(t, string(s.Name), s.Additional["requests.cpu"], want[s.Name])
			if !s.Reserved {
				t.Errorf("stage %s not reserved", s.Name)
			}
		}
	})
	t.Run("RollingUpdate has no candidate stage", func(t *testing.T) {
		in := baseInput()
		in.Release.Strategy = StrategyRollingUpdate
		in.Release.CandidateReplicas = 0
		res := Evaluate(in)
		if len(res.Stages) != 3 || res.Stages[0].Name != StagePromotion {
			t.Fatalf("stages = %+v", res.Stages)
		}
		eqQ(t, "required", res.Required["requests.cpu"], "200m")
		if hasFinding(res, codeRollbackInterrupted) {
			t.Error("rollback assumption is BlueGreen-only")
		}
	})
	t.Run("promotion not reserved", func(t *testing.T) {
		in := baseInput()
		in.Policy.ReservePromotion = false
		res := Evaluate(in)
		eqQ(t, "required", res.Required["requests.cpu"], "200m")
		if !hasFinding(res, codePromotionNotReserved) {
			t.Error("missing PromotionNotReserved assumption")
		}
	})
	t.Run("new template larger than production", func(t *testing.T) {
		in := baseInput()
		in.Release.Workload.Template = tmplOf(ctr("app", rl("cpu", "300m", "memory", "64Mi"), nil))
		res := Evaluate(in)
		// Old pods are already in quota usage; promotion adds N_p new pods.
		eqQ(t, "required", res.Required["requests.cpu"], "1200m")
	})
	t.Run("existing new-template pods are not counted twice", func(t *testing.T) {
		in := baseInput()
		in.Release.ExistingCandidatePods = 2
		res := Evaluate(in)
		eqQ(t, "required", res.Required["requests.cpu"], "200m")
		in.Release.ExistingPromotedPods = 5
		res = Evaluate(in)
		eqQ(t, "required never negative", res.Required["requests.cpu"], "0")
	})
	t.Run("candidate growth beyond the plan offsets nothing and is reported", func(t *testing.T) {
		in := baseInput()
		// Green's own HPA grew it to 6 pods; the plan had 2. Only the planned
		// 2 offset the peak: the promotion's 2 pods stay required (C24).
		in.Release.ExistingCandidatePods = 6
		res := Evaluate(in)
		if res.AttributableCandidatePods != 2 {
			t.Fatalf("attributable candidate pods = %d, want 2", res.AttributableCandidatePods)
		}
		eqQ(t, "required", res.Required["requests.cpu"], "200m")
		if !hasFinding(res, codeCandidateBeyondPlan) {
			t.Error("missing CandidateBeyondPlan finding")
		}
		in.Release.ExistingCandidatePods = 2
		if res := Evaluate(in); hasFinding(res, codeCandidateBeyondPlan) {
			t.Error("CandidateBeyondPlan reported for a candidate within plan")
		}
	})
}

// AT8: Green fits but the promotion peak does not.
func TestGreenFitsPromotionDoesNot(t *testing.T) {
	in := baseInput()
	in.Constraints = []Constraint{quota("compute", rl("requests.cpu", "500m"), rl("requests.cpu", "200m"))}
	if res := Evaluate(in); res.Decision != DecisionInsufficient {
		t.Fatalf("with promotion reserved: %s (%s)", res.Decision, res.Message)
	}
	in.Policy.ReservePromotion = false
	if res := Evaluate(in); res.Decision != DecisionFits {
		t.Fatalf("Green alone should fit: %s (%s)", res.Decision, res.Message)
	}
}

// AT7 / T05 / T06: Green fits but production HPA headroom does not.
func TestHPAHeadroom(t *testing.T) {
	hpa := &HPA{Name: "podinfo", MinReplicas: 2, MaxReplicas: 10}
	newIn := func(mode Protection) Input {
		in := baseInput()
		in.Policy.ReservePromotion = false // isolate Green + headroom
		in.Policy.Protection = mode
		in.Release.BaselineHPA = hpa
		in.Constraints = []Constraint{quota("compute", rl("requests.cpu", "500m"), rl("requests.cpu", "200m"))}
		return in
	}
	cases := []struct {
		mode      Protection
		pods      int32
		headroom  string
		decision  Decision
		remaining string
	}{
		{Protection{Mode: ProtectionNone}, 0, "0", DecisionFits, "100m"},
		{Protection{Mode: ProtectionNextScaleUp}, 2, "200m", DecisionInsufficient, "-100m"},
		{Protection{Mode: ProtectionMaxReplicas}, 8, "800m", DecisionInsufficient, "-700m"},
		{Protection{Mode: ProtectionFixedReplicas, Replicas: 1}, 1, "100m", DecisionFits, "0"},
		{Protection{Mode: ProtectionPercentage, Percentage: 50}, 1, "100m", DecisionFits, "0"},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode.Mode), func(t *testing.T) {
			res := Evaluate(newIn(tc.mode))
			if res.Decision != tc.decision {
				t.Fatalf("decision = %s, want %s: %s", res.Decision, tc.decision, res.Message)
			}
			if len(res.Headroom) != 1 || res.Headroom[0].Pods != tc.pods {
				t.Fatalf("headroom = %+v, want %d pods", res.Headroom, tc.pods)
			}
			cr := find(res, "ResourceQuota/team-a/compute", "requests.cpu")
			eqQ(t, "headroom", cr.Headroom, tc.headroom)
			eqQ(t, "remaining", cr.Remaining, tc.remaining)
			eqQ(t, "protected headroom", res.ProtectedHeadroom["requests.cpu"], tc.headroom)
			if (tc.mode.Mode == ProtectionNextScaleUp) != hasFinding(res, codeNoRecentScaleEvents) {
				t.Error("NextScaleUp must state its limited-protection assumption")
			}
		})
	}
	t.Run("headroom grows the promotion stage", func(t *testing.T) {
		in := newIn(Protection{Mode: ProtectionNextScaleUp})
		in.Policy.ReservePromotion = true
		res := Evaluate(in)
		// G (2) + S = (N_p 2 + h 2) new pods = 6 pods.
		eqQ(t, "required", res.Required["pods"], "6")
	})
	t.Run("headroom uses the larger of old and new pod", func(t *testing.T) {
		in := newIn(Protection{Mode: ProtectionNextScaleUp})
		big := tmplOf(ctr("app", rl("cpu", "250m", "memory", "64Mi"), nil))
		in.Release.Baseline = &big
		res := Evaluate(in)
		eqQ(t, "headroom", res.ProtectedHeadroom["requests.cpu"], "500m")
	})
	t.Run("other protected workloads in the namespace", func(t *testing.T) {
		in := newIn(Protection{Mode: ProtectionNone})
		in.Policy.Protection = Protection{Mode: ProtectionNextScaleUp}
		in.Release.BaselineHPA = nil
		in.Protected = []ProtectedWorkload{
			{Name: "api", Namespace: ns, Template: app(), CurrentReplicas: 1, HPA: &HPA{Name: "api", MinReplicas: 1, MaxReplicas: 3}},
			{Name: "elsewhere", Namespace: "other", Template: app(), CurrentReplicas: 1, HPA: &HPA{Name: "x", MinReplicas: 1, MaxReplicas: 9}},
			{Name: "fixed", Namespace: ns, Template: app(), CurrentReplicas: 3},
		}
		res := Evaluate(in)
		cr := find(res, "ResourceQuota/team-a/compute", "requests.cpu")
		// api: 1 -> min(max(2,4),3) = 3, so 2 pods; other namespace ignored; no HPA ignored.
		eqQ(t, "headroom", cr.Headroom, "200m")
	})
	t.Run("release workload listed as protected is counted once", func(t *testing.T) {
		in := newIn(Protection{Mode: ProtectionNextScaleUp})
		in.Protected = []ProtectedWorkload{{Name: "podinfo-primary", Namespace: ns, Template: app(), CurrentReplicas: 2, HPA: hpa}}
		res := Evaluate(in)
		eqQ(t, "headroom", res.ProtectedHeadroom["requests.cpu"], "200m")
		if !hasFinding(res, codeDuplicateProtected) {
			t.Error("missing ProtectedWorkloadIsRelease finding")
		}
	})
	t.Run("candidate HPA growth is reported", func(t *testing.T) {
		in := newIn(Protection{Mode: ProtectionNone})
		in.Release.CandidateHPA = hpa
		if !hasFinding(Evaluate(in), codeCandidateGrowth) {
			t.Error("missing CandidateHPAGrowthNotReserved")
		}
	})
}

// AT6 / T16: overlapping quotas are each checked; their capacity is never summed.
func TestOverlappingQuotas(t *testing.T) {
	in := baseInput()
	in.Constraints = []Constraint{
		quota("wide", rl("requests.cpu", "10"), rl("requests.cpu", "200m")),
		quota("tight", rl("requests.cpu", "600m", "pods", "20"), rl("requests.cpu", "250m", "pods", "2")),
	}
	res := Evaluate(in)
	if res.Decision != DecisionInsufficient {
		t.Fatalf("the tighter quota must reject: %s", res.Message)
	}
	if res.Limiting == nil || res.Limiting.Domain != "ResourceQuota/team-a/tight" {
		t.Errorf("limiting = %+v", res.Limiting)
	}
	eqQ(t, "available is the minimum", res.Available["requests.cpu"], "350m")

	// Each quota alone has 300m left: 600m in total, but 400m must fit in each.
	in.Constraints = []Constraint{
		quota("a", rl("requests.cpu", "500m"), rl("requests.cpu", "200m")),
		quota("b", rl("requests.cpu", "500m"), rl("requests.cpu", "200m")),
	}
	if res := Evaluate(in); res.Decision != DecisionInsufficient {
		t.Fatalf("summing capacities would wrongly approve: %s", res.Message)
	}

	// Results are ordered by domain then resource.
	in.Constraints[0].Hard = rl("requests.cpu", "1", "pods", "10")
	in.Constraints[0].Used = rl("requests.cpu", "0", "pods", "0")
	res = Evaluate(in)
	order := make([]string, 0, len(res.Constraints))
	for _, c := range res.Constraints {
		order = append(order, c.Domain+" "+string(c.Resource))
	}
	if p := find(res, "ResourceQuota/team-a/a", "pods"); p == nil || p.Status != StatusEvaluated {
		t.Errorf("pods entry = %+v", p)
	}
	want := "ResourceQuota/team-a/a pods,ResourceQuota/team-a/a requests.cpu,ResourceQuota/team-a/b requests.cpu"
	if strings.Join(order, ",") != want {
		t.Errorf("order = %v", order)
	}
}

// AT5: no ResourceQuota in the namespace.
func TestNoQuota(t *testing.T) {
	in := baseInput()
	res := Evaluate(in)
	if res.Decision != DecisionFits || res.Reason != ReasonNoConstraints {
		t.Fatalf("got %s/%s", res.Decision, res.Reason)
	}
	in.Constraints = []Constraint{{Kind: "ResourceQuota", Namespace: "other", Name: "q", Namespaces: []string{"other"},
		Hard: rl("requests.cpu", "0"), Used: rl("requests.cpu", "0")}}
	if res := Evaluate(in); res.Reason != ReasonNoConstraints || len(res.Constraints) != 0 {
		t.Fatalf("a quota in another namespace must not apply: %+v", res.Constraints)
	}
	if !hasFinding(res, codeQuotaOnly) {
		t.Error("even without quota, the result must say it is not a scheduling guarantee")
	}
}

func TestFailClosed(t *testing.T) {
	cases := []struct {
		name     string
		mut      func(in *Input)
		decision Decision
		reason   ReasonCode
		finding  string
	}{
		{"quota limit not yet in status", func(in *Input) {
			c := quota("q", rl("requests.cpu", "1"), rl("requests.cpu", "0"))
			c.Unsynced = []corev1.ResourceName{"requests.memory"}
			in.Constraints = []Constraint{c}
		}, DecisionUnknown, ReasonQuotaStatusUnknown, codeQuotaStatusUnknown},
		{"no usage for a hard limit", func(in *Input) {
			in.Constraints = []Constraint{quota("q", rl("requests.cpu", "1", "pods", "10"), rl("requests.cpu", "0"))}
		}, DecisionUnknown, ReasonQuotaStatusUnknown, codeQuotaStatusUnknown},
		{"ReplicaSet count quota", func(in *Input) {
			in.Constraints = []Constraint{quota("q", rl("count/replicasets.apps", "10"), rl("count/replicasets.apps", "1"))}
		}, DecisionUnsupported, ReasonUnsupported, codeReplicaSetQuota},
		{"unknown quota resource", func(in *Input) {
			in.Constraints = []Constraint{quota("q", rl("example.com/widgets", "1"), rl("example.com/widgets", "0"))}
		}, DecisionUnsupported, ReasonUnsupported, codeUnsupportedResource},
		{"unsupported scope", func(in *Input) {
			c := quota("q", rl("requests.cpu", "10"), rl("requests.cpu", "0"))
			c.Scopes = []corev1.ResourceQuotaScope{"VolumeAttributesClass"}
			in.Constraints = []Constraint{c}
		}, DecisionUnsupported, ReasonUnsupported, codeUnsupportedScope},
		{"insufficient wins over unknown", func(in *Input) {
			c := quota("q", rl("requests.cpu", "100m"), rl("requests.cpu", "0"))
			c.Unsynced = []corev1.ResourceName{"requests.memory"}
			in.Constraints = []Constraint{c}
		}, DecisionInsufficient, ReasonInsufficientQuota, codeQuotaStatusUnknown},
		{"missing cpu request with a cpu quota (admission 'must specify')", func(in *Input) {
			in.Release.Workload.Template = tmplOf(ctr("app", rl("memory", "64Mi"), nil))
			in.Constraints = []Constraint{quota("q", rl("requests.cpu", "10"), rl("requests.cpu", "0"))}
		}, DecisionUnsupported, ReasonAdmissionWouldReject, codeMissingQuotaResource},
		{"LimitRange max would reject", func(in *Input) {
			in.LimitRanges = map[string][]corev1.LimitRange{ns: {lr("max", corev1.LimitRangeItem{
				Type: corev1.LimitTypeContainer, Max: rl("cpu", "150m")})}}
		}, DecisionUnsupported, ReasonAdmissionWouldReject, ""},
		{"pod-level resources", func(in *Input) {
			in.Release.Workload.Template.Spec.Resources = &corev1.ResourceRequirements{Requests: rl("cpu", "1")}
		}, DecisionUnsupported, ReasonUnsupported, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput()
			tc.mut(&in)
			res := Evaluate(in)
			if res.Decision != tc.decision || res.Reason != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s: %s", res.Decision, res.Reason, tc.decision, tc.reason, res.Message)
			}
			if tc.finding != "" && !hasFinding(res, tc.finding) {
				t.Errorf("missing finding %s in %+v", tc.finding, res.Findings)
			}
			if res.Message == "" {
				t.Error("empty message")
			}
		})
	}
}

func TestPolicyAndObjectCounts(t *testing.T) {
	in := baseInput()
	in.Policy.Limits = false
	in.Policy.EphemeralStorage = false
	in.Constraints = []Constraint{quota("q",
		rl("limits.cpu", "1m", "requests.ephemeral-storage", "1", "count/configmaps", "1", "services", "1"),
		rl("limits.cpu", "0", "requests.ephemeral-storage", "0", "count/configmaps", "1", "services", "1"))}
	res := Evaluate(in)
	if res.Decision != DecisionFits || res.Reason != ReasonNoConstraints {
		t.Fatalf("got %s/%s: %s", res.Decision, res.Reason, res.Message)
	}
	statuses := map[corev1.ResourceName]ConstraintStatus{}
	for _, c := range res.Constraints {
		statuses[c.Resource] = c.Status
	}
	want := map[corev1.ResourceName]ConstraintStatus{"limits.cpu": StatusSkippedByPolicy,
		"requests.ephemeral-storage": StatusSkippedByPolicy, "count/configmaps": StatusNotAffected, "services": StatusNotAffected}
	for r, s := range want {
		if statuses[r] != s {
			t.Errorf("%s: %s, want %s", r, statuses[r], s)
		}
	}
	if !hasFinding(res, codeObjectCountNotUsed) {
		t.Error("object-count quotas must be reported as an assumption")
	}
}

func TestScopedQuotas(t *testing.T) {
	pcQuota := func(op corev1.ScopeSelectorOperator, vals ...string) Constraint {
		c := quota("pc", rl("requests.cpu", "100m"), rl("requests.cpu", "0"))
		c.ScopeSelector = &corev1.ScopeSelector{MatchExpressions: []corev1.ScopedResourceSelectorRequirement{
			{ScopeName: corev1.ResourceQuotaScopePriorityClass, Operator: op, Values: vals}}}
		return c
	}
	t.Run("release pods outside the scope", func(t *testing.T) {
		in := baseInput()
		in.Constraints = []Constraint{pcQuota(corev1.ScopeSelectorOpIn, "high")}
		res := Evaluate(in)
		if res.Decision != DecisionFits || res.Constraints[0].Status != StatusNotAffected {
			t.Fatalf("got %s, %+v", res.Decision, res.Constraints)
		}
	})
	t.Run("release pods inside the scope", func(t *testing.T) {
		in := baseInput()
		in.Release.Workload.Template.Spec.PriorityClassName = "high"
		in.Constraints = []Constraint{pcQuota(corev1.ScopeSelectorOpIn, "high")}
		if res := Evaluate(in); res.Decision != DecisionInsufficient {
			t.Fatalf("got %s", res.Decision)
		}
	})
	t.Run("headroom of production pods outside the scope is not charged", func(t *testing.T) {
		in := baseInput()
		in.Policy.ReservePromotion = false
		in.Release.Workload.Template.Spec.PriorityClassName = "high"
		in.Release.BaselineHPA = &HPA{Name: "h", MinReplicas: 1, MaxReplicas: 10}
		in.Constraints = []Constraint{pcQuota(corev1.ScopeSelectorOpIn, "high")}
		in.Constraints[0].Hard = rl("requests.cpu", "10")
		res := Evaluate(in)
		// Production may grow with either template; the new one matches, so headroom counts.
		if find(res, "ResourceQuota/team-a/pc", "requests.cpu").Headroom.Sign() <= 0 {
			t.Fatalf("headroom not charged: %+v", res.ProtectedHeadroom)
		}
		in.Protected = []ProtectedWorkload{{Name: "batch", Namespace: ns, Template: app(), CurrentReplicas: 2,
			HPA: &HPA{Name: "b", MinReplicas: 1, MaxReplicas: 10}}}
		before := find(res, "ResourceQuota/team-a/pc", "requests.cpu").Headroom
		after := find(Evaluate(in), "ResourceQuota/team-a/pc", "requests.cpu").Headroom
		if before.Cmp(after) != 0 {
			t.Errorf("a protected workload without the priority class changed the scoped headroom: %s -> %s",
				before.String(), after.String())
		}
	})
	t.Run("BestEffort quota does not charge burstable pods", func(t *testing.T) {
		in := baseInput()
		c := quota("be", rl("pods", "1"), rl("pods", "1"))
		c.Scopes = []corev1.ResourceQuotaScope{corev1.ResourceQuotaScopeBestEffort}
		in.Constraints = []Constraint{c}
		if res := Evaluate(in); res.Decision != DecisionFits {
			t.Fatalf("got %s", res.Decision)
		}
	})
}

// AT9 / T07 / T15 (engine part): reservations of other releases.
func TestReservations(t *testing.T) {
	in := baseInput()
	in.Constraints = []Constraint{quota("q", rl("requests.cpu", "1"), rl("requests.cpu", "200m"))}
	if res := Evaluate(in); res.Decision != DecisionFits {
		t.Fatalf("without reservations: %s", res.Message)
	}
	in.Reservations = []Reservation{{Owner: "team-a/other", Namespace: ns, Outstanding: rl("requests.cpu", "500m")}}
	res := Evaluate(in)
	if res.Decision != DecisionInsufficient {
		t.Fatalf("with a 500m reservation: %s", res.Message)
	}
	eqQ(t, "reserved", find(res, "ResourceQuota/team-a/q", "requests.cpu").Reserved, "500m")

	in.Reservations[0].Namespace = "other"
	if res := Evaluate(in); res.Decision != DecisionFits {
		t.Fatalf("a reservation in another namespace must not count: %s", res.Message)
	}
	in.Reservations[0].Namespace = ns
	in.Reservations[0].Scope = &PodScope{PriorityClassName: "high"}
	c := in.Constraints[0]
	c.ScopeSelector = &corev1.ScopeSelector{MatchExpressions: []corev1.ScopedResourceSelectorRequirement{
		{ScopeName: corev1.ResourceQuotaScopePriorityClass, Operator: corev1.ScopeSelectorOpDoesNotExist}}}
	in.Constraints = []Constraint{c}
	if res := Evaluate(in); res.Decision != DecisionFits {
		t.Fatalf("a reservation outside the quota scope must not count: %s", res.Message)
	}
	in.Reservations[0].Scope = nil
	if res := Evaluate(in); res.Decision != DecisionInsufficient {
		t.Fatalf("a reservation with unknown scope must count (conservative): %s", res.Message)
	}
}

func TestLimitRangeDefaultsInEvaluation(t *testing.T) {
	in := baseInput()
	bare := tmplOf(ctr("app", nil, nil))
	in.Release.Workload.Template = bare
	in.Release.Baseline = &bare
	in.LimitRanges = map[string][]corev1.LimitRange{ns: {lr("defaults", corev1.LimitRangeItem{
		Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "250m", "memory", "32Mi"),
		Default: rl("cpu", "500m", "memory", "64Mi")})}}
	in.Constraints = []Constraint{quota("q", rl("requests.cpu", "1", "limits.memory", "1Gi"),
		rl("requests.cpu", "0", "limits.memory", "0"))}
	res := Evaluate(in)
	eqQ(t, "candidate requests.cpu", res.CandidatePod["requests.cpu"], "250m")
	if res.Decision != DecisionFits {
		t.Fatalf("4 x 250m = 1 CPU fits exactly: %s", res.Message)
	}
	in.LimitRanges[ns][0].Spec.Limits[0].DefaultRequest = rl("cpu", "251m", "memory", "32Mi")
	if res := Evaluate(in); res.Decision != DecisionInsufficient {
		t.Fatalf("4 x 251m must not fit: %s", res.Message)
	}
	// The LimitRange of another namespace does not apply.
	in.LimitRanges = map[string][]corev1.LimitRange{"other": in.LimitRanges[ns]}
	if res := Evaluate(in); res.Decision != DecisionUnsupported || res.Reason != ReasonAdmissionWouldReject {
		t.Fatalf("without defaults the cpu quota requires explicit requests: %s/%s", res.Decision, res.Reason)
	}
}

func TestInvalidInput(t *testing.T) {
	cases := map[string]func(in *Input){
		"missing namespace":       func(in *Input) { in.Release.Namespace = "" },
		"unknown strategy":        func(in *Input) { in.Release.Strategy = "Canary" },
		"zero candidate replicas": func(in *Input) { in.Release.CandidateReplicas = 0 },
		"negative baseline":       func(in *Input) { in.Release.BaselineReplicas = -1 },
		"negative existing pods":  func(in *Input) { in.Release.ExistingPromotedPods = -1 },
		"no containers":           func(in *Input) { in.Release.Workload.Template.Spec.Containers = nil },
		"negative request":        func(in *Input) { in.Release.Workload.Template.Spec.Containers[0].Resources.Requests["cpu"] = q("-1") },
		"negative quota hard":     func(in *Input) { in.Constraints = []Constraint{quota("q", rl("pods", "-1"), rl("pods", "0"))} },
		"negative quota used":     func(in *Input) { in.Constraints = []Constraint{quota("q", rl("pods", "1"), rl("pods", "-1"))} },
		"constraint without name": func(in *Input) { in.Constraints = []Constraint{{Kind: "ResourceQuota", Namespaces: []string{ns}}} },
		"unknown protection mode": func(in *Input) { in.Policy.Protection.Mode = "Everything" },
		"FixedReplicas without n": func(in *Input) { in.Policy.Protection = Protection{Mode: ProtectionFixedReplicas} },
		"Percentage out of range": func(in *Input) { in.Policy.Protection = Protection{Mode: ProtectionPercentage, Percentage: 1001} },
		"HPA min above max":       func(in *Input) { in.Release.BaselineHPA = &HPA{Name: "h", MinReplicas: 5, MaxReplicas: 2} },
		"HPA zero max":            func(in *Input) { in.Release.BaselineHPA = &HPA{Name: "h"} },
		"HPA bad policy": func(in *Input) {
			in.Release.BaselineHPA = &HPA{Name: "h", MinReplicas: 1, MaxReplicas: 3, BehaviorSet: true, ScaleUp: &autoscalingHPARules0}
		},
		"negative LimitRange": func(in *Input) {
			in.LimitRanges = map[string][]corev1.LimitRange{ns: {lr("x", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Max: rl("cpu", "-1")})}}
		},
		"negative overhead":      func(in *Input) { in.RuntimeClasses = map[string]corev1.ResourceList{"x": rl("cpu", "-1")} },
		"reservation without ns": func(in *Input) { in.Reservations = []Reservation{{Owner: "x", Outstanding: rl("pods", "1")}} },
		"negative reservation": func(in *Input) {
			in.Reservations = []Reservation{{Owner: "x", Namespace: ns, Outstanding: rl("pods", "-1")}}
		},
		"protected without ns": func(in *Input) { in.Protected = []ProtectedWorkload{{Name: "x", Template: app()}} },
		"protected negative count": func(in *Input) {
			in.Protected = []ProtectedWorkload{{Name: "x", Namespace: ns, Template: app(), CurrentReplicas: -1}}
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			in := baseInput()
			in.Constraints = []Constraint{quota("q", rl("requests.cpu", "100"), rl("requests.cpu", "0"))}
			mut(&in)
			res := Evaluate(in)
			if res.Decision != DecisionUnknown || res.Reason != ReasonInvalidInput {
				t.Fatalf("got %s/%s, want Unknown/InvalidInput", res.Decision, res.Reason)
			}
			if len(res.Findings) == 0 || res.Findings[0].Kind != FindingInvalid {
				t.Errorf("findings = %+v", res.Findings)
			}
		})
	}
}

// Shuffled input must give byte-identical results.
func TestDeterminism(t *testing.T) {
	in := baseInput()
	in.Release.BaselineHPA = &HPA{Name: "h", MinReplicas: 2, MaxReplicas: 10}
	in.Constraints = []Constraint{
		quota("a", rl("requests.cpu", "10", "pods", "100", "count/configmaps", "5"), rl("requests.cpu", "1", "pods", "3", "count/configmaps", "1")),
		quota("b", rl("requests.memory", "10Gi", "limits.cpu", "20"), rl("requests.memory", "1Gi", "limits.cpu", "1")),
		quota("c", rl("requests.ephemeral-storage", "10Gi"), rl("requests.ephemeral-storage", "0")),
	}
	in.Protected = []ProtectedWorkload{
		{Name: "x", Namespace: ns, Template: app(), CurrentReplicas: 1, HPA: &HPA{Name: "x", MinReplicas: 1, MaxReplicas: 5}},
		{Name: "y", Namespace: ns, Template: app(), CurrentReplicas: 2, HPA: &HPA{Name: "y", MinReplicas: 1, MaxReplicas: 5}},
	}
	in.Reservations = []Reservation{
		{Owner: "r1", Namespace: ns, Outstanding: rl("requests.cpu", "300m")},
		{Owner: "r2", Namespace: ns, Outstanding: rl("requests.cpu", "200m", "pods", "2")},
	}
	in.LimitRanges = map[string][]corev1.LimitRange{ns: {
		lr("a", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Max: rl("cpu", "4")}),
		lr("b", corev1.LimitRangeItem{Type: corev1.LimitTypePod, Max: rl("cpu", "8")}),
	}}
	want := mustJSON(t, Evaluate(in))
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		rng.Shuffle(len(in.Constraints), func(i, j int) { in.Constraints[i], in.Constraints[j] = in.Constraints[j], in.Constraints[i] })
		rng.Shuffle(len(in.Protected), func(i, j int) { in.Protected[i], in.Protected[j] = in.Protected[j], in.Protected[i] })
		rng.Shuffle(len(in.Reservations), func(i, j int) { in.Reservations[i], in.Reservations[j] = in.Reservations[j], in.Reservations[i] })
		lrs := in.LimitRanges[ns]
		rng.Shuffle(len(lrs), func(i, j int) { lrs[i], lrs[j] = lrs[j], lrs[i] })
		if got := mustJSON(t, Evaluate(in)); got != want {
			t.Fatalf("result depends on input order:\n%s\n%s", got, want)
		}
	}
}

func TestEvaluateDoesNotMutateInput(t *testing.T) {
	in := baseInput()
	in.Constraints = []Constraint{quota("q", rl("requests.cpu", "1"), rl("requests.cpu", "0"))}
	in.LimitRanges = map[string][]corev1.LimitRange{ns: {lr("d", corev1.LimitRangeItem{
		Type: corev1.LimitTypeContainer, DefaultRequest: rl("memory", "1Mi")})}}
	before := mustJSON(t, in)
	_ = Evaluate(in)
	if after := mustJSON(t, in); after != before {
		t.Fatal("Evaluate modified its input")
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAdmissionRejectionMessage(t *testing.T) {
	in := baseInput()
	in.Release.Workload.Template = tmplOf(ctr("app", rl("memory", "64Mi"), nil))
	in.Constraints = []Constraint{quota("q", rl("requests.cpu", "10"), rl("requests.cpu", "0"))}
	msg := Evaluate(in).Message
	if !strings.Contains(msg, `must specify requests.cpu for container "app"`) ||
		strings.Count(msg, "admission would reject") != 1 {
		t.Errorf("message = %q", msg)
	}
}
