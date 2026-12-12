/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/arikle-mishmipa/capacityops/internal/capacity"
)

// Quota admission parity: the engine's predictions are compared with the real
// kube-apiserver admission chain (ResourceQuota, LimitRanger, RuntimeClass and
// Priority plugins) that envtest runs.
//
// envtest runs no kube-controller-manager and no scheduler, so:
//   - quota status (status.hard and status.used) is written by the test
//     through the status subresource; admission itself then adds the usage of
//     each admitted pod;
//   - deleting a pod never lowers usage, and pods never terminate, so
//     terminating-pod accounting cannot be checked here (unit tests and the
//     Phase 1 Kind measurements cover it);
//   - pods stay Pending: nothing here says anything about scheduling.

const (
	paritySyncNS     = "parity-sync"
	parityPriority   = "parity-high"
	parityRuntime    = "parity-overhead"
	parityNoRuntime  = "parity-missing"
	parityAdmitWaits = 10 * time.Second
)

func prl(kv ...string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return out
}

func pctr(name string, req, lim corev1.ResourceList) corev1.Container {
	return corev1.Container{Name: name, Image: "registry.invalid/app:1",
		Resources: corev1.ResourceRequirements{Requests: req, Limits: lim}}
}

func ptmpl(cs ...corev1.Container) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "parity"}},
		Spec: corev1.PodSpec{Containers: cs}}
}

func pmod(t corev1.PodTemplateSpec, f func(*corev1.PodSpec)) corev1.PodTemplateSpec {
	f(&t.Spec)
	return t
}

type parityQuota struct {
	name          string
	hard          corev1.ResourceList // spec.hard
	statusHard    corev1.ResourceList // nil: same as spec.hard
	used          corev1.ResourceList // nil: zero for every status.hard key
	scopes        []corev1.ResourceQuotaScope
	scopeSelector *corev1.ScopeSelector
}

type parityCase struct {
	name   string
	tmpl   corev1.PodTemplateSpec
	quotas []parityQuota
	limits []corev1.LimitRangeItem
	// want is the number of pods admission admits and the engine approves.
	want int
	// tries is how many pods to create; 0 means want+1 (expect a refusal).
	tries int
	// reject is a substring of the admission error for pod want+1.
	reject string
	// decision and reason are the engine's answer for want+1 pods.
	decision capacity.Decision
	reason   capacity.ReasonCode
}

var paritySyncFlip bool

// syncQuotaInformer waits until quota admission sees every quota write made so
// far. Admission reads quotas from one informer over all namespaces, and watch
// events arrive in resourceVersion order: once admission sees the newest
// status of the sync quota, it sees every earlier quota write too.
func syncQuotaInformer() {
	paritySyncFlip = !paritySyncFlip
	hard := "0"
	if paritySyncFlip {
		hard = "1"
	}
	var q corev1.ResourceQuota
	Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: paritySyncNS, Name: "sync"}, &q)).To(Succeed())
	q.Status = corev1.ResourceQuotaStatus{Hard: prl("pods", hard), Used: prl("pods", "0")}
	Expect(k8sClient.Status().Update(ctx, &q)).To(Succeed())
	probe := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: paritySyncNS},
		Spec: corev1.PodSpec{Containers: []corev1.Container{pctr("p", nil, nil)}}}
	Eventually(func() bool {
		return (k8sClient.Create(ctx, probe.DeepCopy(), client.DryRunAll) == nil) == paritySyncFlip
	}).WithTimeout(parityAdmitWaits).WithPolling(20 * time.Millisecond).Should(BeTrue())
}

func createNamespace(name string) {
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})).To(Succeed())
}

// setupParity creates the namespace, LimitRange and quotas with initialized
// status, then waits for admission to see them.
func setupParity(ns string, pc parityCase) {
	createNamespace(ns)
	if len(pc.limits) > 0 {
		Expect(k8sClient.Create(ctx, &corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: "limits", Namespace: ns},
			Spec: corev1.LimitRangeSpec{Limits: pc.limits}})).To(Succeed())
	}
	for _, pq := range pc.quotas {
		q := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: pq.name, Namespace: ns},
			Spec: corev1.ResourceQuotaSpec{Hard: pq.hard, Scopes: pq.scopes, ScopeSelector: pq.scopeSelector}}
		Expect(k8sClient.Create(ctx, q)).To(Succeed())
		statusHard := pq.statusHard
		if statusHard == nil {
			statusHard = pq.hard
		}
		used := pq.used
		if used == nil {
			used = corev1.ResourceList{}
			for n := range statusHard {
				used[n] = resource.MustParse("0")
			}
		}
		q.Status = corev1.ResourceQuotaStatus{Hard: statusHard, Used: used}
		Expect(k8sClient.Status().Update(ctx, q)).To(Succeed())
	}
	syncQuotaInformer()
}

// parityInput reads the namespace like a controller would and builds the
// engine input for one release of `replicas` new pods (no promotion, no HPA).
func parityInput(ns string, tmpl corev1.PodTemplateSpec) capacity.Input {
	var rqs corev1.ResourceQuotaList
	Expect(k8sClient.List(ctx, &rqs, client.InNamespace(ns))).To(Succeed())
	var lrs corev1.LimitRangeList
	Expect(k8sClient.List(ctx, &lrs, client.InNamespace(ns))).To(Succeed())
	var rcs nodev1.RuntimeClassList
	Expect(k8sClient.List(ctx, &rcs)).To(Succeed())
	p := capacity.DefaultPolicy()
	p.ReservePromotion = false
	p.Protection = capacity.Protection{Mode: capacity.ProtectionNone}
	in := capacity.Input{Policy: p,
		Release: capacity.Release{Namespace: ns, Name: "parity", Strategy: capacity.StrategyBlueGreen,
			Workload: capacity.WorkloadSpec{Template: tmpl}},
		LimitRanges:    map[string][]corev1.LimitRange{ns: lrs.Items},
		RuntimeClasses: capacity.RuntimeClassOverheads(rcs.Items)}
	for i := range rqs.Items {
		in.Constraints = append(in.Constraints, capacity.FromResourceQuota(&rqs.Items[i]))
	}
	return in
}

func evaluateN(in capacity.Input, n int) capacity.Result {
	in.Release.CandidateReplicas = int32(n)
	return capacity.Evaluate(in)
}

func quotaUsed(ns string) map[string]corev1.ResourceList {
	var rqs corev1.ResourceQuotaList
	Expect(k8sClient.List(ctx, &rqs, client.InNamespace(ns))).To(Succeed())
	out := map[string]corev1.ResourceList{}
	for _, q := range rqs.Items {
		out[q.Name] = q.Status.Used.DeepCopy()
	}
	return out
}

// expectChargeParity checks that the usage admission added for one pod equals
// the engine's per-pod charge, for every quota and every tracked resource.
func expectChargeParity(ns string, in capacity.Input, before, after map[string]corev1.ResourceList) {
	res := evaluateN(in, 1)
	charge := capacity.ChargePod(in.Release.Workload.Template, in.LimitRanges[ns], in.RuntimeClasses)
	for _, c := range in.Constraints {
		affected := true
		for _, cr := range res.Constraints {
			if cr.Domain == c.ID() && cr.Status == capacity.StatusNotAffected {
				affected = false
			}
		}
		for n := range c.Hard {
			b, a := before[c.Name][n], after[c.Name][n]
			delta := a.DeepCopy()
			delta.Sub(b)
			want := resource.MustParse("0")
			if q, ok := charge.Usage[n]; ok && affected {
				want = q
			}
			Expect(delta.Cmp(want)).To(BeZero(), "quota %s %s: admission charged %s, engine predicts %s",
				c.Name, n, delta.String(), want.String())
		}
	}
}

func admitPods(ns string, tmpl corev1.PodTemplateSpec, tries int, onFirst func()) (int, error) {
	for i := range tries {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("p%d", i), Namespace: ns,
			Labels: tmpl.Labels}, Spec: *tmpl.Spec.DeepCopy()}
		if err := k8sClient.Create(ctx, pod); err != nil {
			return i, err
		}
		if i == 0 && onFirst != nil {
			onFirst()
		}
	}
	return tries, nil
}

var _ = Describe("Quota admission parity (envtest kube-apiserver)", Ordered, func() {
	BeforeAll(func() {
		createNamespace(paritySyncNS)
		Expect(k8sClient.Create(ctx, &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "sync", Namespace: paritySyncNS},
			Spec: corev1.ResourceQuotaSpec{Hard: prl("pods", "1")}})).To(Succeed())
		paritySyncFlip = true // the first sync sets hard pods=0 and waits for a refusal
		syncQuotaInformer()

		Expect(k8sClient.Create(ctx, &schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: parityPriority},
			Value: 1000})).To(Succeed())
		Expect(k8sClient.Create(ctx, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: parityRuntime},
			Handler: "runc", Overhead: &nodev1.Overhead{PodFixed: prl("cpu", "100m", "memory", "10Mi")}})).To(Succeed())
		createNamespace("parity-ready")
		ready := ptmpl(pctr("a", prl("cpu", "1m"), nil))
		ready.Spec.PriorityClassName = parityPriority
		ready.Spec.RuntimeClassName = new(parityRuntime)
		Eventually(func() error {
			return k8sClient.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ready", Namespace: "parity-ready"},
				Spec: ready.Spec}, client.DryRunAll)
		}).WithTimeout(parityAdmitWaits).Should(Succeed())
	})

	app := ptmpl(pctr("app", prl("cpu", "300m", "memory", "100Mi", "ephemeral-storage", "30Mi"),
		prl("cpu", "400m", "memory", "200Mi", "ephemeral-storage", "60Mi")))
	exceeded := "exceeded quota"
	insufficient, quotaReason := capacity.DecisionInsufficient, capacity.ReasonInsufficientQuota
	rejects, rejectReason := capacity.DecisionUnsupported, capacity.ReasonAdmissionWouldReject
	pcSelector := &corev1.ScopeSelector{MatchExpressions: []corev1.ScopedResourceSelectorRequirement{
		{ScopeName: corev1.ResourceQuotaScopePriorityClass, Operator: corev1.ScopeSelectorOpIn, Values: []string{parityPriority}}}}
	sidecar := pctr("proxy", prl("cpu", "100m"), nil)
	sidecar.RestartPolicy = new(corev1.ContainerRestartPolicyAlways)

	cases := []parityCase{
		{name: "CPU requests (AT2, T02)", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1")}},
			want: 3, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "exact boundary", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "900m")}},
			want: 3, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "existing usage", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1"),
			used: prl("requests.cpu", "500m")}}, want: 1, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "zero available", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1"),
			used: prl("requests.cpu", "1")}}, want: 0, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "memory requests (AT3, T03)", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("requests.memory", "500Mi"),
			used: prl("requests.memory", "100Mi")}}, want: 4, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "memory limits", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("limits.memory", "500Mi")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "CPU limits", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("limits.cpu", "1")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "ephemeral storage requests and limits", tmpl: app, quotas: []parityQuota{{name: "q",
			hard: prl("requests.ephemeral-storage", "100Mi", "limits.ephemeral-storage", "150Mi")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "plain cpu and memory names", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("cpu", "1", "memory", "1Gi")}},
			want: 3, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "pod count (AT4)", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("pods", "3"), used: prl("pods", "1")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "count/pods", tmpl: app, quotas: []parityQuota{{name: "q", hard: prl("count/pods", "2")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "overlapping quotas, same resource (AT6, T16)", tmpl: app, quotas: []parityQuota{
			{name: "wide", hard: prl("requests.cpu", "10")}, {name: "tight", hard: prl("requests.cpu", "700m")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "overlapping quotas, different resources", tmpl: app, quotas: []parityQuota{
			{name: "count", hard: prl("pods", "10"), used: prl("pods", "8")},
			{name: "mem", hard: prl("requests.memory", "1Gi")}},
			want: 2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "sidecar and init container aggregation",
			tmpl: pmod(ptmpl(pctr("app", prl("cpu", "200m"), nil)), func(s *corev1.PodSpec) {
				// sidecar 100m, then an init container of 250m that runs next to it:
				// max(250+100, 200+100) = 350m per pod.
				s.InitContainers = []corev1.Container{sidecar, pctr("migrate", prl("cpu", "250m"), nil)}
			}),
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1")}},
			want:   2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "RuntimeClass pod overhead",
			tmpl: pmod(ptmpl(pctr("app", prl("cpu", "200m"), prl("cpu", "300m"))), func(s *corev1.PodSpec) {
				s.RuntimeClassName = new(parityRuntime)
			}),
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1", "limits.cpu", "2")}},
			want:   3, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "LimitRange defaultRequest and default (T22)", tmpl: ptmpl(pctr("app", nil, nil)),
			limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer,
				DefaultRequest: prl("cpu", "250m"), Default: prl("cpu", "500m")}},
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1", "limits.cpu", "1500m")}},
			want:   3, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "LimitRange max becomes the default", tmpl: ptmpl(pctr("app", nil, nil)),
			limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer, Max: prl("cpu", "400m")}},
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1")}},
			want:   2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "limit-only container: request defaults to the limit", tmpl: ptmpl(pctr("app", nil, prl("cpu", "400m"))),
			limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer, DefaultRequest: prl("cpu", "100m")}},
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "1")}},
			want:   2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "quota requires a value the pod does not set", tmpl: ptmpl(pctr("app", prl("cpu", "100m"), nil)),
			quotas: []parityQuota{{name: "q", hard: prl("requests.memory", "1Gi")}},
			want:   0, reject: "must specify", decision: rejects, reason: rejectReason},
		{name: "LimitRange max refuses the pod", tmpl: app,
			limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer, Max: prl("cpu", "300m")}},
			quotas: []parityQuota{{name: "q", hard: prl("requests.cpu", "10")}},
			want:   0, reject: "maximum cpu usage per Container", decision: rejects, reason: rejectReason},
		{name: "LimitRange limit/request ratio refuses the pod", tmpl: app,
			limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer, MaxLimitRequestRatio: prl("cpu", "1")}},
			want:   0, reject: "limit to request ratio", decision: rejects, reason: rejectReason},
		{name: "missing RuntimeClass", tmpl: pmod(app, func(s *corev1.PodSpec) { s.RuntimeClassName = new(parityNoRuntime) }),
			quotas: []parityQuota{{name: "q", hard: prl("pods", "10")}},
			want:   0, reject: parityNoRuntime, decision: rejects, reason: rejectReason},
		{name: "quota status without usage", tmpl: app, quotas: []parityQuota{{name: "q",
			hard: prl("requests.cpu", "1", "pods", "10"), used: prl("requests.cpu", "0")}},
			want: 0, reject: "status unknown", decision: capacity.DecisionUnknown, reason: capacity.ReasonQuotaStatusUnknown},
		{name: "PriorityClass scope, pod outside it", tmpl: app,
			quotas: []parityQuota{{name: "q", hard: prl("pods", "0"), scopeSelector: pcSelector}}, want: 3, tries: 3},
		{name: "PriorityClass scope, pod inside it", tmpl: pmod(app, func(s *corev1.PodSpec) { s.PriorityClassName = parityPriority }),
			quotas: []parityQuota{{name: "q", hard: prl("pods", "1"), scopeSelector: pcSelector}},
			want:   1, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "BestEffort scope, burstable pod", tmpl: app,
			quotas: []parityQuota{{name: "q", hard: prl("pods", "0"), scopes: []corev1.ResourceQuotaScope{"BestEffort"}}},
			want:   3, tries: 3},
		{name: "BestEffort scope, best-effort pod", tmpl: ptmpl(pctr("app", nil, nil)),
			quotas: []parityQuota{{name: "q", hard: prl("pods", "1"), scopes: []corev1.ResourceQuotaScope{"BestEffort"}}},
			want:   1, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "Terminating scope", tmpl: pmod(app, func(s *corev1.PodSpec) { s.ActiveDeadlineSeconds = new(int64(60)) }),
			quotas: []parityQuota{
				{name: "term", hard: prl("requests.cpu", "300m"), scopes: []corev1.ResourceQuotaScope{"Terminating"}},
				{name: "notterm", hard: prl("pods", "0"), scopes: []corev1.ResourceQuotaScope{"NotTerminating"}}},
			want: 1, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "CrossNamespacePodAffinity scope", tmpl: pmod(app, func(s *corev1.PodSpec) {
			s.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 1,
					PodAffinityTerm: corev1.PodAffinityTerm{TopologyKey: "kubernetes.io/hostname", Namespaces: []string{"other"},
						LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}}}}}}
		}),
			quotas: []parityQuota{{name: "q", hard: prl("pods", "1"), scopes: []corev1.ResourceQuotaScope{"CrossNamespacePodAffinity"}}},
			want:   1, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "extended resource", tmpl: ptmpl(pctr("app", prl("cpu", "100m", "example.com/widget", "1"), prl("example.com/widget", "1"))),
			quotas: []parityQuota{{name: "q", hard: prl("requests.example.com/widget", "2")}},
			want:   2, reject: exceeded, decision: insufficient, reason: quotaReason},
		{name: "hugepages", tmpl: ptmpl(pctr("app", prl("cpu", "100m", "memory", "10Mi", "hugepages-2Mi", "2Mi"),
			prl("memory", "10Mi", "hugepages-2Mi", "2Mi"))),
			quotas: []parityQuota{{name: "q", hard: prl("requests.hugepages-2Mi", "5Mi")}},
			want:   2, reject: exceeded, decision: insufficient, reason: quotaReason},
	}

	for i, pc := range cases {
		It(pc.name, func() {
			ns := fmt.Sprintf("parity-%02d", i)
			setupParity(ns, pc)
			in := parityInput(ns, pc.tmpl)
			tries := pc.tries
			if tries == 0 {
				tries = pc.want + 1
			}

			By("asking the engine how many pods fit")
			engineFits := 0
			var last capacity.Result
			for n := 1; n <= tries; n++ {
				last = evaluateN(in, n)
				if last.Decision != capacity.DecisionFits {
					break
				}
				engineFits = n
			}

			By("creating the pods through real admission")
			before := quotaUsed(ns)
			admitted, err := admitPods(ns, pc.tmpl, tries, func() {
				expectChargeParity(ns, in, before, quotaUsed(ns))
			})

			Expect(admitted).To(Equal(pc.want), "admission admitted %d pods (err: %v)", admitted, err)
			Expect(engineFits).To(Equal(pc.want), "engine approved %d pods (last: %s %s)", engineFits,
				last.Decision, last.Message)
			if pc.tries != 0 {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(pc.reject)))
			Expect(last.Decision).To(Equal(pc.decision), last.Message)
			Expect(last.Reason).To(Equal(pc.reason), last.Message)
			GinkgoWriter.Printf("admission: %v\nengine:    %s/%s: %s\n", err, last.Decision, last.Reason, last.Message)
		})
	}

	It("is stricter than admission while a new limit is not yet synced to status", func() {
		pc := parityCase{tmpl: app, quotas: []parityQuota{{name: "q",
			hard:       prl("requests.cpu", "1", "pods", "1"),
			statusHard: prl("requests.cpu", "1"), used: prl("requests.cpu", "0")}}}
		ns := "parity-unsynced"
		setupParity(ns, pc)
		res := evaluateN(parityInput(ns, pc.tmpl), 1)
		Expect(res.Decision).To(Equal(capacity.DecisionUnknown), res.Message)
		Expect(res.Reason).To(Equal(capacity.ReasonQuotaStatusUnknown))

		// Admission enforces status.hard only: the pods limit in spec.hard is
		// ignored until the quota controller copies it.
		admitted, err := admitPods(ns, pc.tmpl, 4, nil)
		Expect(admitted).To(Equal(3), "err: %v", err)
		Expect(err).To(MatchError(ContainSubstring(exceeded)))
	})
})
