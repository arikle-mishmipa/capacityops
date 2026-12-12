/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func always() *corev1.ContainerRestartPolicy {
	p := corev1.ContainerRestartPolicyAlways
	return &p
}

func TestChargePodAggregation(t *testing.T) {
	sidecar := func(name, cpu string) corev1.Container {
		c := ctr(name, rl("cpu", cpu), nil)
		c.RestartPolicy = always()
		return c
	}
	cases := []struct {
		name    string
		spec    corev1.PodSpec
		wantCPU string
	}{
		{"single container", corev1.PodSpec{Containers: []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "100m"},
		{"containers are summed", corev1.PodSpec{Containers: []corev1.Container{
			ctr("a", rl("cpu", "100m"), nil), ctr("b", rl("cpu", "250m"), nil)}}, "350m"},
		{"init container smaller than app", corev1.PodSpec{
			InitContainers: []corev1.Container{ctr("init", rl("cpu", "50m"), nil)},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "100m"},
		{"init container larger than app", corev1.PodSpec{
			InitContainers: []corev1.Container{ctr("init", rl("cpu", "500m"), nil)},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "500m"},
		{"init containers take the max, not the sum", corev1.PodSpec{
			InitContainers: []corev1.Container{ctr("i1", rl("cpu", "300m"), nil), ctr("i2", rl("cpu", "200m"), nil)},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "300m"},
		{"sidecar adds to app", corev1.PodSpec{
			InitContainers: []corev1.Container{sidecar("proxy", "50m")},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "150m"},
		// init after the sidecar runs next to it: 400m + 50m = 450m > 150m.
		{"init after sidecar includes the sidecar", corev1.PodSpec{
			InitContainers: []corev1.Container{sidecar("proxy", "50m"), ctr("migrate", rl("cpu", "400m"), nil)},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "450m"},
		// init before the sidecar does not: max(400m, 150m) = 400m.
		{"init before sidecar excludes the sidecar", corev1.PodSpec{
			InitContainers: []corev1.Container{ctr("migrate", rl("cpu", "400m"), nil), sidecar("proxy", "50m")},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "400m"},
		{"two sidecars accumulate", corev1.PodSpec{
			InitContainers: []corev1.Container{sidecar("s1", "50m"), sidecar("s2", "60m"), ctr("i", rl("cpu", "100m"), nil)},
			Containers:     []corev1.Container{ctr("a", rl("cpu", "100m"), nil)}}, "210m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ChargePod(corev1.PodTemplateSpec{Spec: tc.spec}, nil, nil)
			eqQ(t, "requests.cpu", c.Usage[corev1.ResourceRequestsCPU], tc.wantCPU)
			eqQ(t, "cpu", c.Usage[corev1.ResourceCPU], tc.wantCPU)
			eqQ(t, "pods", c.Usage[corev1.ResourcePods], "1")
			eqQ(t, "count/pods", c.Usage[resCountPods], "1")
		})
	}
}

func TestChargePodDefaultsAndOverhead(t *testing.T) {
	t.Run("request defaults to limit", func(t *testing.T) {
		c := ChargePod(tmplOf(ctr("a", nil, rl("cpu", "300m", "memory", "1Gi"))), nil, nil)
		eqQ(t, "requests.cpu", c.Usage[corev1.ResourceRequestsCPU], "300m")
		eqQ(t, "limits.memory", c.Usage[corev1.ResourceLimitsMemory], "1Gi")
	})
	t.Run("RuntimeClass overhead added to requests and to non-zero limits only", func(t *testing.T) {
		tm := tmplOf(ctr("a", rl("cpu", "100m", "memory", "64Mi"), rl("cpu", "200m")))
		rc := "kata"
		tm.Spec.RuntimeClassName = &rc
		c := ChargePod(tm, nil, map[string]corev1.ResourceList{"kata": rl("cpu", "250m", "memory", "120Mi")})
		eqQ(t, "requests.cpu", c.Usage[corev1.ResourceRequestsCPU], "350m")
		eqQ(t, "requests.memory", c.Usage[corev1.ResourceRequestsMemory], "184Mi")
		eqQ(t, "limits.cpu", c.Usage[corev1.ResourceLimitsCPU], "450m")
		if _, ok := c.Usage[corev1.ResourceLimitsMemory]; ok {
			t.Error("no memory limit was set, so overhead must not create one")
		}
	})
	t.Run("missing RuntimeClass is an admission rejection", func(t *testing.T) {
		tm := app()
		rc := "missing"
		tm.Spec.RuntimeClassName = &rc
		if c := ChargePod(tm, nil, nil); !c.rejected() {
			t.Fatal("expected rejection")
		}
	})
	t.Run("pod-level resources are unsupported", func(t *testing.T) {
		tm := app()
		tm.Spec.Resources = &corev1.ResourceRequirements{Requests: rl("cpu", "1")}
		if c := ChargePod(tm, nil, nil); !c.unsupported() {
			t.Fatal("expected unsupported")
		}
	})
	t.Run("resource claims are unsupported", func(t *testing.T) {
		tm := app()
		tm.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu"}}
		if c := ChargePod(tm, nil, nil); !c.unsupported() {
			t.Fatal("expected unsupported")
		}
	})
	t.Run("hugepages and extended resources", func(t *testing.T) {
		c := ChargePod(tmplOf(ctr("a", rl("cpu", "1", "hugepages-2Mi", "4Mi", "example.com/gpu", "2"),
			rl("hugepages-2Mi", "4Mi", "example.com/gpu", "2"))), nil, nil)
		eqQ(t, "hugepages-2Mi", c.Usage["hugepages-2Mi"], "4Mi")
		eqQ(t, "requests.hugepages-2Mi", c.Usage["requests.hugepages-2Mi"], "4Mi")
		eqQ(t, "requests.example.com/gpu", c.Usage["requests.example.com/gpu"], "2")
	})
	t.Run("ephemeral storage", func(t *testing.T) {
		c := ChargePod(app(), nil, nil)
		eqQ(t, "requests.ephemeral-storage", c.Usage[corev1.ResourceRequestsEphemeralStorage], "10Mi")
		eqQ(t, "ephemeral-storage", c.Usage[corev1.ResourceEphemeralStorage], "10Mi")
		eqQ(t, "limits.ephemeral-storage", c.Usage[corev1.ResourceLimitsEphemeralStorage], "20Mi")
	})
}

func lr(name string, items ...corev1.LimitRangeItem) corev1.LimitRange {
	return corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: corev1.LimitRangeSpec{Limits: items}}
}

func TestChargePodLimitRange(t *testing.T) {
	bare := tmplOf(ctr("a", nil, nil))
	cases := []struct {
		name       string
		tmpl       corev1.PodTemplateSpec
		lrs        []corev1.LimitRange
		wantReqCPU string
		wantLimCPU string
		rejected   bool
		unsupp     bool
	}{
		{name: "defaultRequest and default", tmpl: bare, lrs: []corev1.LimitRange{lr("d", corev1.LimitRangeItem{
			Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "150m"), Default: rl("cpu", "300m")})},
			wantReqCPU: "150m", wantLimCPU: "300m"},
		{name: "default only: request defaults to the default limit", tmpl: bare, lrs: []corev1.LimitRange{
			lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Default: rl("cpu", "300m")})},
			wantReqCPU: "300m", wantLimCPU: "300m"},
		{name: "max only: limit and request default to max", tmpl: bare, lrs: []corev1.LimitRange{
			lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Max: rl("cpu", "500m")})},
			wantReqCPU: "500m", wantLimCPU: "500m"},
		{name: "explicit values win over defaults",
			tmpl: tmplOf(ctr("a", rl("cpu", "50m"), rl("cpu", "80m"))),
			lrs: []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer,
				DefaultRequest: rl("cpu", "150m"), Default: rl("cpu", "300m")})},
			wantReqCPU: "50m", wantLimCPU: "80m"},
		{name: "limit-only container keeps request = limit, not defaultRequest",
			tmpl: tmplOf(ctr("a", nil, rl("cpu", "400m"))),
			lrs: []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer,
				DefaultRequest: rl("cpu", "150m"), Default: rl("cpu", "300m")})},
			wantReqCPU: "400m", wantLimCPU: "400m"},
		{name: "request above defaulted limit is rejected",
			tmpl: tmplOf(ctr("a", rl("cpu", "1"), nil)),
			lrs: []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer,
				Default: rl("cpu", "500m")})},
			rejected: true},
		{name: "below container min is rejected",
			tmpl:     tmplOf(ctr("a", rl("cpu", "10m"), rl("cpu", "10m"))),
			lrs:      []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Min: rl("cpu", "50m")})},
			rejected: true},
		{name: "above container max is rejected",
			tmpl:     tmplOf(ctr("a", rl("cpu", "1"), rl("cpu", "2"))),
			lrs:      []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, Max: rl("cpu", "1")})},
			rejected: true},
		{name: "limit/request ratio is enforced",
			tmpl: tmplOf(ctr("a", rl("cpu", "100m"), rl("cpu", "1"))),
			lrs: []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer,
				MaxLimitRequestRatio: rl("cpu", "4")})},
			rejected: true},
		{name: "pod max is enforced on the aggregate",
			tmpl:     tmplOf(ctr("a", rl("cpu", "300m"), rl("cpu", "300m")), ctr("b", rl("cpu", "300m"), rl("cpu", "300m"))),
			lrs:      []corev1.LimitRange{lr("p", corev1.LimitRangeItem{Type: corev1.LimitTypePod, Max: rl("cpu", "500m")})},
			rejected: true},
		{name: "conflicting defaults from two LimitRanges are unsupported", tmpl: bare, lrs: []corev1.LimitRange{
			lr("a", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "100m")}),
			lr("b", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "200m")})},
			unsupp: true, wantReqCPU: "100m"},
		{name: "identical defaults from two LimitRanges are fine", tmpl: bare, lrs: []corev1.LimitRange{
			lr("b", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "100m")}),
			lr("a", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer, DefaultRequest: rl("cpu", "100m")})},
			wantReqCPU: "100m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ChargePod(tc.tmpl, tc.lrs, nil)
			if c.rejected() != tc.rejected {
				t.Fatalf("rejected = %v, want %v (%v)", c.rejected(), tc.rejected, c.Findings)
			}
			if c.unsupported() != tc.unsupp {
				t.Fatalf("unsupported = %v, want %v (%v)", c.unsupported(), tc.unsupp, c.Findings)
			}
			if tc.wantReqCPU != "" {
				eqQ(t, "requests.cpu", c.Usage[corev1.ResourceRequestsCPU], tc.wantReqCPU)
			}
			if tc.wantLimCPU != "" {
				eqQ(t, "limits.cpu", c.Usage[corev1.ResourceLimitsCPU], tc.wantLimCPU)
			}
		})
	}
	t.Run("init containers get defaults too", func(t *testing.T) {
		tm := tmplOf(ctr("a", rl("cpu", "100m"), nil))
		tm.Spec.InitContainers = []corev1.Container{ctr("init", nil, nil)}
		c := ChargePod(tm, []corev1.LimitRange{lr("d", corev1.LimitRangeItem{Type: corev1.LimitTypeContainer,
			DefaultRequest: rl("cpu", "700m")})}, nil)
		eqQ(t, "requests.cpu", c.Usage[corev1.ResourceRequestsCPU], "700m")
	})
}

func TestPodScope(t *testing.T) {
	tm := app()
	if s := ChargePod(tm, nil, nil).Scope; s.BestEffort || s.Terminating || s.CrossNamespaceAffinity {
		t.Fatalf("unexpected scope %+v", s)
	}
	be := tmplOf(ctr("a", rl("ephemeral-storage", "1Gi"), nil))
	if !ChargePod(be, nil, nil).Scope.BestEffort {
		t.Fatal("no cpu/memory requests or limits must be BestEffort")
	}
	zero := tmplOf(ctr("a", rl("cpu", "0"), nil))
	if !ChargePod(zero, nil, nil).Scope.BestEffort {
		t.Fatal("zero requests are BestEffort, like the QoS helper")
	}
	tm.Spec.ActiveDeadlineSeconds = int64p(0)
	tm.Spec.PriorityClassName = "high"
	tm.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
		PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
			Weight: 1, PodAffinityTerm: corev1.PodAffinityTerm{Namespaces: []string{"other"}, TopologyKey: "x"}}}}}
	s := ChargePod(tm, nil, nil).Scope
	if !s.Terminating || s.PriorityClassName != "high" || !s.CrossNamespaceAffinity {
		t.Fatalf("unexpected scope %+v", s)
	}
}

func TestMissingForQuota(t *testing.T) {
	tm := tmplOf(ctr("a", rl("cpu", "100m"), nil), ctr("b", nil, nil))
	c := ChargePod(tm, nil, nil)
	missing := c.missingForQuota(rl("requests.cpu", "1", "limits.memory", "1Gi", "pods", "10"))
	got := strings.Join(missing, ";")
	for _, want := range []string{`requests.cpu for container "b"`, `limits.memory for container "a"`, `limits.memory for container "b"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if len(c.missingForQuota(rl("pods", "10", "requests.ephemeral-storage", "1Gi"))) != 0 {
		t.Error("only cpu and memory quotas require explicit values")
	}
}

func TestPodChargedTerminating(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	del := metav1.NewTime(now.Add(-10 * time.Second)) // deletion timestamp already includes the grace period
	cases := []struct {
		name     string
		pod      corev1.Pod
		charged  bool
		consumed bool
	}{
		{"running", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}, true, true},
		{"pending", corev1.Pod{}, true, true},
		{"succeeded", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}, false, false},
		{"failed", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed}}, false, false},
		{"terminating within grace", corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &del,
			DeletionGracePeriodSeconds: int64p(30)}}, true, false},
		{"terminating past grace", corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &del,
			DeletionGracePeriodSeconds: int64p(5)}}, false, false},
		{"terminating without grace field", corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &del}}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PodCharged(&tc.pod, now); got != tc.charged {
				t.Errorf("PodCharged = %v, want %v", got, tc.charged)
			}
			if got := CountsAsConsumed(&tc.pod, now); got != tc.consumed {
				t.Errorf("CountsAsConsumed = %v, want %v", got, tc.consumed)
			}
		})
	}
}
