/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"fmt"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Test fixtures for the Phase C ledger and controller tests. envtest runs a
// real kube-apiserver and etcd, but no controller-manager and no scheduler:
// quota status, ReplicaSets, pods and Deployment status are written by the
// tests to simulate what those controllers would do. That is simulated
// lifecycle behaviour, not verified real-cluster behaviour.

const nsLabel = "capacityops.test/ns"

var fixtureSeq int

// eventLog collects events without ever blocking.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) Eventf(_ runtime.Object, _ runtime.Object, eventtype, reason, _, note string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, eventtype+" "+reason+" "+fmt.Sprintf(note, args...))
}

func (l *eventLog) has(reason string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if strings.Contains(e, " "+reason+" ") {
			return true
		}
	}
	return false
}

type fixture struct {
	ns     string
	policy string
	clk    *clocktesting.FakeClock
	events *eventLog
	r      *ReleaseRequestReconciler
	sweep  *CapacityPolicyReconciler
}

// testBackoff retries conflicts quickly but enough for heavy contention.
var testBackoff = wait.Backoff{Steps: 12, Duration: 5 * time.Millisecond, Factor: 1.5, Jitter: 1, Cap: 200 * time.Millisecond}

// newFixture creates a namespace and an enforce-mode policy that selects only it.
func newFixture(mutate func(*capacityv1alpha1.CapacityPolicySpec)) *fixture {
	fixtureSeq++
	f := &fixture{ns: fmt.Sprintf("ledger-%d", fixtureSeq), clk: clocktesting.NewFakeClock(time.Now()), events: &eventLog{}}
	f.policy = "pol-" + f.ns
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: f.ns,
		Labels: map[string]string{nsLabel: f.ns}}})).To(Succeed())
	p := &capacityv1alpha1.CapacityPolicy{ObjectMeta: metav1.ObjectMeta{Name: f.policy},
		Spec: capacityv1alpha1.CapacityPolicySpec{
			NamespaceSelector: metav1.LabelSelector{MatchLabels: map[string]string{nsLabel: f.ns}},
			Mode:              capacityv1alpha1.ModeEnforce, MaxConcurrentRollouts: 5}}
	if mutate != nil {
		mutate(&p.Spec)
	}
	Expect(k8sClient.Create(ctx, p)).To(Succeed())
	f.r = f.reconciler(k8sClient)
	f.sweep = &CapacityPolicyReconciler{Client: k8sClient, APIReader: k8sClient, Clock: f.clk, Recorder: f.events,
		Store: &reservation.Store{Reader: k8sClient, Writer: k8sClient}, Backoff: testBackoff}
	DeferCleanup(f.cleanup)
	return f
}

// reconciler returns a new controller instance on client c (a separate client
// models a separate operator process).
func (f *fixture) reconciler(c client.Client) *ReleaseRequestReconciler {
	return &ReleaseRequestReconciler{Client: c, APIReader: c, Scheme: c.Scheme(), Clock: f.clk, Recorder: f.events,
		Store: &reservation.Store{Reader: c, Writer: c}, Backoff: testBackoff}
}

func (f *fixture) cleanup() {
	var rrs capacityv1alpha1.ReleaseRequestList
	Expect(k8sClient.List(ctx, &rrs, client.InNamespace(f.ns))).To(Succeed())
	for i := range rrs.Items {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &rrs.Items[i]))).To(Succeed())
	}
	deletePolicy(f.policy)
}

// deletePolicy removes a test policy, dropping the ledger finalizer first.
func deletePolicy(name string) {
	Eventually(func() error {
		var p capacityv1alpha1.CapacityPolicy
		if err := k8sClient.Get(ctx, client.ObjectKey{Name: name}, &p); err != nil {
			return client.IgnoreNotFound(err)
		}
		if controllerutil.RemoveFinalizer(&p, reservation.LedgerFinalizer) {
			if err := k8sClient.Update(ctx, &p); err != nil {
				return err
			}
		}
		return client.IgnoreNotFound(k8sClient.Delete(ctx, &p))
	}).Should(Succeed())
}

func rlist(kv ...string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := 0; i < len(kv); i += 2 {
		out[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return out
}

// quota creates a ResourceQuota and writes its status as the quota controller would.
func (f *fixture) quota(name string, hard, used corev1.ResourceList) {
	q := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: f.ns},
		Spec: corev1.ResourceQuotaSpec{Hard: hard}}
	Expect(k8sClient.Create(ctx, q)).To(Succeed())
	q.Status = corev1.ResourceQuotaStatus{Hard: hard.DeepCopy(), Used: used.DeepCopy()}
	Expect(k8sClient.Status().Update(ctx, q)).To(Succeed())
}

// setHard changes a quota's hard limit in spec and in the synced status, as
// the quota controller would after a spec change.
func (f *fixture) setHard(name string, hard corev1.ResourceList) {
	Eventually(func() error {
		var q corev1.ResourceQuota
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: name}, &q); err != nil {
			return err
		}
		q.Spec.Hard = hard
		if err := k8sClient.Update(ctx, &q); err != nil {
			return err
		}
		q.Status.Hard = hard.DeepCopy()
		return k8sClient.Status().Update(ctx, &q)
	}).Should(Succeed())
}

func appTemplate(app, cpu string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": app}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "example.invalid/app:1",
			Resources: corev1.ResourceRequirements{Requests: rlist("cpu", cpu, "memory", "64Mi")}}}}}
}

// deploy creates a Deployment. replicas nil leaves spec.replicas unset.
func (f *fixture) deploy(name string, replicas *int32, cpu string) *appsv1.Deployment {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: f.ns},
		Spec: appsv1.DeploymentSpec{Replicas: replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: appTemplate(name, cpu)}}
	Expect(k8sClient.Create(ctx, d)).To(Succeed())
	return d
}

// blueGreen creates a Green target scaled to 0 (as Flagger leaves it after
// initialization; the API server would default an unset spec.replicas to 1)
// and a production baseline with 2 replicas, each pod charging cpu. Flagger's
// rule then starts Green at the baseline's 2 replicas: G = 2 pods, S = 2 pods,
// peak = 4 pods. It returns Green.
func (f *fixture) blueGreen(app, cpu string) *appsv1.Deployment {
	f.deploy(app+"-primary", new(int32(2)), cpu)
	return f.deploy(app, new(int32(0)), cpu)
}

func (f *fixture) release(name, target string, mutate func(*capacityv1alpha1.ReleaseRequestSpec)) *capacityv1alpha1.ReleaseRequest {
	rr := &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: f.ns},
		Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: target},
			Baseline: &capacityv1alpha1.WorkloadReference{Name: target + "-primary"}}}
	if mutate != nil {
		mutate(&rr.Spec)
	}
	Expect(k8sClient.Create(ctx, rr)).To(Succeed())
	return rr
}

// reconcileWith runs one reconcile of rr on reconciler r.
func reconcileWith(r *ReleaseRequestReconciler, rr *capacityv1alpha1.ReleaseRequest) error {
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rr)})
	return err
}

// settle reconciles rr until its status stops changing (at most 6 times).
func (f *fixture) settle(rr *capacityv1alpha1.ReleaseRequest) *capacityv1alpha1.ReleaseRequest {
	var last string
	for range 6 {
		Expect(reconcileWith(f.r, rr)).To(Succeed())
		got := f.get(rr)
		if got.ResourceVersion == last {
			return got
		}
		last = got.ResourceVersion
	}
	return f.get(rr)
}

func (f *fixture) get(rr *capacityv1alpha1.ReleaseRequest) *capacityv1alpha1.ReleaseRequest {
	var out capacityv1alpha1.ReleaseRequest
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rr), &out)).To(Succeed())
	return &out
}

func (f *fixture) getPolicy() *capacityv1alpha1.CapacityPolicy {
	var p capacityv1alpha1.CapacityPolicy
	Expect(k8sClient.Get(ctx, client.ObjectKey{Name: f.policy}, &p)).To(Succeed())
	return &p
}

func (f *fixture) ledger() []capacityv1alpha1.LedgerReservation {
	return f.getPolicy().Status.Reservations
}

// entryOf returns rr's ledger entry in any policy, or nil.
func entryOf(rr *capacityv1alpha1.ReleaseRequest) *capacityv1alpha1.LedgerReservation {
	var list capacityv1alpha1.CapacityPolicyList
	Expect(k8sClient.List(ctx, &list)).To(Succeed())
	if loc := reservation.FindEntry(list.Items, rr.UID); loc != nil {
		return loc.Entry
	}
	return nil
}

// authorized evaluates the ledger's authorization rule for rr with fresh reads.
func (f *fixture) authorized(rr *capacityv1alpha1.ReleaseRequest) reservation.Authorization {
	b, err := reservation.ResolveBinding(ctx, k8sClient, f.ns)
	Expect(err).NotTo(HaveOccurred())
	cur := f.get(rr)
	snap, err := reservation.LoadSnapshot(ctx, k8sClient, cur, nil, nil, f.clk.Now(), nil)
	rev := ""
	if err == nil {
		rev = snap.Revision
	}
	return reservation.Authorize(b.Policy(), b.Policies, cur.UID, rev, f.clk.Now())
}

// runPods simulates the Deployment and ReplicaSet controllers: it creates a
// ReplicaSet for d's current template and n pods owned by it. The pods pass
// the real ResourceQuota admission of envtest's kube-apiserver, which charges
// them to quota status.used (and refuses them if they do not fit).
func (f *fixture) runPods(d *appsv1.Deployment, n int) []*corev1.Pod {
	var cur appsv1.Deployment
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(d), &cur)).To(Succeed())
	fixtureSeq++
	hash := fmt.Sprintf("h%d", fixtureSeq)
	tmpl := *cur.Spec.Template.DeepCopy()
	tmpl.Labels = map[string]string{"app": cur.Name, appsv1.DefaultDeploymentUniqueLabelKey: hash}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: cur.Name + "-" + hash, Namespace: f.ns,
		Labels:          tmpl.Labels,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: cur.Name, UID: cur.UID, Controller: new(true)}}},
		Spec: appsv1.ReplicaSetSpec{Replicas: new(int32(n)), Selector: &metav1.LabelSelector{MatchLabels: tmpl.Labels}, Template: tmpl}}
	Expect(k8sClient.Create(ctx, rs)).To(Succeed())
	pods := make([]*corev1.Pod, 0, n)
	for i := range n {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%d", rs.Name, i), Namespace: f.ns,
			Labels:          tmpl.Labels,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: rs.UID, Controller: new(true)}}},
			Spec: *tmpl.Spec.DeepCopy()}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		pods = append(pods, p)
	}
	return pods
}

// addUsed adds cpu and pods to a quota's status.used (negative to release).
func (f *fixture) addUsed(quota string, cpu resource.Quantity, pods int64) {
	Eventually(func() error {
		var q corev1.ResourceQuota
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: quota}, &q); err != nil {
			return err
		}
		c := q.Status.Used[corev1.ResourceRequestsCPU]
		c.Add(cpu)
		pc := q.Status.Used[corev1.ResourcePods]
		pc.Add(*resource.NewQuantity(pods, resource.DecimalSI))
		q.Status.Used[corev1.ResourceRequestsCPU], q.Status.Used[corev1.ResourcePods] = c, pc
		return k8sClient.Status().Update(ctx, &q)
	}).Should(Succeed())
}

// deletePods removes pods for good (as after their grace period) and releases
// their usage, as the quota controller would (envtest has none).
func (f *fixture) deletePods(pods []*corev1.Pod, quota string) {
	for _, p := range pods {
		Expect(k8sClient.Delete(ctx, p, client.GracePeriodSeconds(0))).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), &corev1.Pod{}))
		}).Should(BeTrue())
		if quota != "" {
			cpu := p.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU]
			cpu.Neg()
			f.addUsed(quota, cpu, -1)
		}
	}
}

// settleDeployment writes a Deployment status as the controller would once at rest.
func (f *fixture) settleDeployment(d *appsv1.Deployment, replicas int32) {
	Eventually(func() error {
		var cur appsv1.Deployment
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(d), &cur); err != nil {
			return err
		}
		cur.Spec.Replicas = new(replicas)
		if err := k8sClient.Update(ctx, &cur); err != nil {
			return err
		}
		cur.Status = appsv1.DeploymentStatus{ObservedGeneration: cur.Generation, Replicas: replicas,
			UpdatedReplicas: replicas, AvailableReplicas: replicas, ReadyReplicas: replicas}
		return k8sClient.Status().Update(ctx, &cur)
	}).Should(Succeed())
}

// standard is one BlueGreen app (production 2 x 250m = 500m used, release
// peak 1000m) under a cpu quota of hardCPU, and an unreconciled request for it.
func standard(hardCPU string) (*fixture, *capacityv1alpha1.ReleaseRequest) {
	f := newFixture(nil)
	f.quota("compute", rlist("requests.cpu", hardCPU, "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
	f.blueGreen("app", "250m")
	return f, f.release("app-1", "app", nil)
}

// sweepPolicy runs one reconcile of the policy (ledger sweeper) controller.
func sweepPolicy(f *fixture) {
	_, err := f.sweep.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKey{Name: f.policy}})
	Expect(err).NotTo(HaveOccurred())
}

func cond(rr *capacityv1alpha1.ReleaseRequest, typ string) *metav1.Condition {
	for i := range rr.Status.Conditions {
		if rr.Status.Conditions[i].Type == typ {
			return &rr.Status.Conditions[i]
		}
	}
	return nil
}

func quantity(s string) resource.Quantity { return resource.MustParse(s) }

type metav1Duration = metav1.Duration

type appsv1Deployment = appsv1.Deployment
