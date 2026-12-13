/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Phase C scenarios that need more than one namespace, a running manager,
// a full ledger or real RBAC. All run against envtest's kube-apiserver.

var _ = Describe("Ledger platform scenarios (Phase C)", func() {
	It("C02: concurrent requests across namespaces under one policy that all fit are all reserved", func() {
		const group = "capacityops.test/group"
		f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.NamespaceSelector = metav1.LabelSelector{MatchLabels: map[string]string{group: "c02"}}
		})
		fixtures := make([]*fixture, 0, 3)
		fixtures = append(fixtures, f)
		for i := range 2 {
			g := *f
			g.ns = fmt.Sprintf("%s-x%d", f.ns, i)
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: g.ns}})).To(Succeed())
			fixtures = append(fixtures, &g)
		}
		for _, x := range fixtures {
			var ns corev1.Namespace
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: x.ns}, &ns)).To(Succeed())
			if ns.Labels == nil {
				ns.Labels = map[string]string{}
			}
			ns.Labels[group] = "c02"
			Expect(k8sClient.Update(ctx, &ns)).To(Succeed())
		}
		DeferCleanup(func() {
			for _, x := range fixtures[1:] {
				var rrs capacityv1alpha1.ReleaseRequestList
				Expect(k8sClient.List(ctx, &rrs, client.InNamespace(x.ns))).To(Succeed())
				for i := range rrs.Items {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &rrs.Items[i]))).To(Succeed())
				}
			}
		})
		rrs := make([]*capacityv1alpha1.ReleaseRequest, 0, 2*len(fixtures))
		for _, x := range fixtures {
			x.quota("compute", rlist("requests.cpu", "10", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
			for _, app := range []string{"a", "b"} {
				x.blueGreen(app, "250m")
				rrs = append(rrs, x.release(app+"-1", app, nil))
			}
		}
		other, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		r2 := f.reconciler(other)
		var wg sync.WaitGroup
		for round := range 4 {
			for i, rr := range rrs {
				r := f.r
				if (i+round)%2 == 1 {
					r = r2
				}
				wg.Go(func() { defer GinkgoRecover(); Expect(reconcileWith(r, rr)).To(Succeed()) })
			}
		}
		wg.Wait()
		for _, rr := range rrs {
			got := f.settle(rr)
			Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), "%s/%s: %s", got.Namespace, got.Name, got.Status.Reason)
			Expect(f.authorized(got).Allowed).To(BeTrue())
		}
		Expect(f.ledger()).To(HaveLen(len(rrs)), "one entry per request, no duplicates")
		Expect(f.getPolicy().Status.ReservationCount).To(BeEquivalentTo(len(rrs)))
	})

	It("C23: the ledger is bounded at 256 entries, a full ledger queues new requests, and orphans are swept", func() {
		f, rr := standard("10")
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		real := *entryOf(rr)
		// Fill the ledger with entries of requests that no longer exist (as after
		// a crash between deletion and the sweep), all in another namespace so
		// that they occupy slots but charge nothing to this namespace's quota.
		ghost := func(i int) capacityv1alpha1.LedgerReservation {
			e := *real.DeepCopy()
			uid := types.UID(fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
			e.ID = reservation.EntryID(uid)
			e.Request = capacityv1alpha1.ReservationOwner{Namespace: f.ns + "-gone", Name: fmt.Sprintf("ghost-%d", i), UID: uid}
			return e
		}
		fill := func(n int) error {
			p := f.getPolicy()
			p.Status.Reservations = []capacityv1alpha1.LedgerReservation{real}
			for i := 1; i < n; i++ {
				p.Status.Reservations = append(p.Status.Reservations, ghost(i))
			}
			return k8sClient.Status().Update(ctx, p)
		}
		err := fill(capacityv1alpha1.MaxLedgerEntries + 1)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "the schema refuses a 257th entry: %v", err)
		Expect(fill(capacityv1alpha1.MaxLedgerEntries)).To(Succeed())
		full := f.getPolicy()
		raw, err := json.Marshal(full)
		Expect(err).NotTo(HaveOccurred())
		AddReportEntry("C23 full ledger size", fmt.Sprintf("%d entries, %d bytes as JSON", len(full.Status.Reservations), len(raw)))
		Expect(len(raw)).To(BeNumerically("<", 1536*1024), "a full ledger stays far below the 1.5 MiB etcd object limit")

		f.blueGreen("late", "250m")
		late := f.settle(f.release("late-1", "late", nil))
		Expect(late.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(late.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonLedgerFull))
		Expect(entryOf(late)).To(BeNil())

		sweepPolicy(f)
		Expect(f.ledger()).To(HaveLen(1), "orphaned, unclaimed entries are removed; the live one stays")
		Expect(f.ledger()[0].ID).To(Equal(real.ID))
		late = f.settle(late)
		Expect(late.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), late.Status.Reason)
	})

	It("C25: RBAC keeps release authors out of status and the ledger, and the operator away from workloads", func() {
		f, rr := standard("10")
		for _, file := range []string{"role.yaml", "releaserequest_editor_role.yaml", "capacitypolicy_editor_role.yaml"} {
			applyClusterRole(filepath.Join("..", "..", "config", "rbac", file))
		}
		const operatorName = "system:serviceaccount:capacityops-system:capacityops-controller-manager"
		bindings := []client.Object{
			&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "c25-operator-" + f.ns},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "manager-role"},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: operatorName}}},
			&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "c25-dev", Namespace: f.ns},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "releaserequest-editor-role"},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "c25-dev"}}},
			&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "c25-policy-editor-" + f.ns},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "capacitypolicy-editor-role"},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "c25-policy-editor"}}},
		}
		for _, b := range bindings {
			Expect(k8sClient.Create(ctx, b)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, b))).To(Succeed()) })
		}
		operator, dev, editor := userClient(operatorName), userClient("c25-dev"), userClient("c25-policy-editor")
		forbidden := func(err error) {
			ExpectWithOffset(1, apierrors.IsForbidden(err)).To(BeTrue(), "expected Forbidden, got %v", err)
		}

		By("the operator, holding only manager-role, can do its whole job")
		Eventually(func() error { // RBAC bindings take effect asynchronously
			return reconcileWith(f.reconciler(operator), rr)
		}).Should(Succeed())
		rr = f.get(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), rr.Status.Reason)
		Expect(entryOf(rr)).NotTo(BeNil())
		sweeper := &CapacityPolicyReconciler{Client: operator, APIReader: operator, Clock: f.clk, Recorder: f.events,
			Store: &reservation.Store{Reader: operator, Writer: operator}, Backoff: testBackoff}
		_, err := sweeper.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKey{Name: f.policy}})
		Expect(err).NotTo(HaveOccurred())

		By("the operator cannot create, delete or scale workloads, nor write release specs")
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "c25", Namespace: f.ns},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "example.invalid/x:1"}}}}
		forbidden(operator.Create(ctx, pod))
		var d appsv1.Deployment
		Expect(operator.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: "app-primary"}, &d)).To(Succeed())
		forbidden(operator.Delete(ctx, &d))
		d.Spec.Replicas = new(int32(5))
		forbidden(operator.Update(ctx, &d))
		forbidden(operator.SubResource("scale").Update(ctx, &d))
		// Phase D: the Flagger gate creates the ReleaseRequest for a canary's
		// revision, so the operator may create requests, never change or delete them.
		Expect(operator.Create(ctx, &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "op", Namespace: f.ns},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: "app"}}})).To(Succeed())
		cur := f.get(rr)
		cur.Spec.Cancel = true
		forbidden(operator.Update(ctx, cur))
		forbidden(operator.Delete(ctx, cur))

		By("the operator reads storage but cannot change claims, volumes, classes or StatefulSets (storage preflight)")
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "c25-data", Namespace: f.ns},
			Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{Requests: rlist("storage", "1Gi")}}}
		Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
		Expect(operator.List(ctx, &corev1.PersistentVolumeClaimList{}, client.InNamespace(f.ns))).To(Succeed())
		Expect(operator.List(ctx, &corev1.PersistentVolumeList{})).To(Succeed())
		Expect(operator.List(ctx, &storagev1.StorageClassList{})).To(Succeed())
		forbidden(operator.Delete(ctx, pvc))
		pvc.Spec.Resources.Requests = rlist("storage", "2Gi")
		forbidden(operator.Update(ctx, pvc))
		forbidden(operator.Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "c25-pv-" + f.ns},
			Spec: corev1.PersistentVolumeSpec{Capacity: rlist("storage", "1Gi"),
				AccessModes:            []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				PersistentVolumeSource: corev1.PersistentVolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/x"}}}}))
		forbidden(operator.Create(ctx, &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "c25-sc-" + f.ns}, Provisioner: "x"}))
		forbidden(operator.Create(ctx, &storagev1.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "c25-va-" + f.ns},
			Spec: storagev1.VolumeAttachmentSpec{Attacher: "x", NodeName: "n",
				Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: new("pv")}}}))
		sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: f.ns},
			Spec: appsv1.StatefulSetSpec{ServiceName: "db", Replicas: new(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}},
				Template: appTemplate("db", "10m")}}
		Expect(k8sClient.Create(ctx, sts)).To(Succeed())
		forbidden(operator.SubResource("scale").Update(ctx, sts))
		forbidden(operator.Delete(ctx, sts))

		By("a release author can submit and cancel requests in its namespace only, and never write status")
		mine := &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "dev-1", Namespace: f.ns},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: "app"}}}
		Eventually(func() error { return dev.Create(ctx, mine) }).Should(Succeed())
		forbidden(dev.Create(ctx, &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "dev-1", Namespace: "default"},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: "app"}}}))
		forged := f.get(rr)
		forged.Status.Phase = capacityv1alpha1.PhaseDeploying
		forbidden(dev.Status().Update(ctx, forged))
		forbidden(dev.Get(ctx, client.ObjectKey{Name: f.policy}, &capacityv1alpha1.CapacityPolicy{}))
		forbidden(dev.Create(ctx, pod))

		By("a policy editor can change policy specs but not the ledger in status")
		var p capacityv1alpha1.CapacityPolicy
		Expect(editor.Get(ctx, client.ObjectKey{Name: f.policy}, &p)).To(Succeed())
		p.Status.Reservations = nil
		forbidden(editor.Status().Update(ctx, &p))
		Expect(f.ledger()).NotTo(BeEmpty())
		forbidden(editor.Status().Update(ctx, f.getPolicy()))

		By("the status a user cannot forge is not what authorizes anyway")
		Expect(f.authorized(f.get(mine)).Allowed).To(BeFalse())
	})
})

var _ = Describe("Ledger with running managers (Phase C)", func() {
	It("C10 / C07 (watch-driven): a quota increase and a cancellation re-admit queued requests without manual reconciles", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "1", "pods", "40"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("a", "250m")
		f.blueGreen("b", "250m")
		startManager(f)
		ra := f.release("a-1", "a", nil)
		phaseOf := func(rr *capacityv1alpha1.ReleaseRequest) func() capacityv1alpha1.ReleasePhase {
			return func() capacityv1alpha1.ReleasePhase { return f.get(rr).Status.Phase }
		}
		Eventually(phaseOf(ra), 20*time.Second).Should(Equal(capacityv1alpha1.PhaseQueued))

		// 2 CPU: a fits (needs 1000m of 1500m free); b then does not.
		f.setHard("compute", rlist("requests.cpu", "2", "pods", "40"))
		Eventually(phaseOf(ra), 20*time.Second).Should(Equal(capacityv1alpha1.PhaseApproved))
		rb := f.release("b-1", "b", nil)
		Eventually(phaseOf(rb), 20*time.Second).Should(Equal(capacityv1alpha1.PhaseQueued))
		Consistently(phaseOf(rb), 2*time.Second).Should(Equal(capacityv1alpha1.PhaseQueued))

		Eventually(func() error {
			cur := f.get(ra)
			cur.Spec.Cancel = true
			return k8sClient.Update(ctx, cur)
		}).Should(Succeed())
		Eventually(phaseOf(ra), 20*time.Second).Should(Equal(capacityv1alpha1.PhaseCancelled))
		Eventually(phaseOf(rb), 20*time.Second).Should(Equal(capacityv1alpha1.PhaseApproved))
		Expect(f.ledger()).To(HaveLen(1))
		Expect(f.ledger()[0].Request.UID).To(Equal(rb.UID))
	})

	It("T25: two operator replicas running at once (no leader election) never double-book", func() {
		for iter := range 3 {
			f := newFixture(nil)
			f.quota("compute", rlist("requests.cpu", "2", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
			apps := []string{"a", "b", "c"}
			for _, app := range apps {
				f.blueGreen(app, "250m")
			}
			startManager(f)
			startManager(f)
			rrs := make([]*capacityv1alpha1.ReleaseRequest, 0, len(apps))
			for _, app := range apps {
				rrs = append(rrs, f.release(app+"-1", app, nil))
			}
			settled := func() []capacityv1alpha1.ReleasePhase {
				out := make([]capacityv1alpha1.ReleasePhase, 0, len(rrs))
				for _, rr := range rrs {
					out = append(out, f.get(rr).Status.Phase)
				}
				return out
			}
			// Each needs 1000m outstanding; 1000m is free: exactly one fits.
			want := ConsistOf(capacityv1alpha1.PhaseApproved, capacityv1alpha1.PhaseQueued, capacityv1alpha1.PhaseQueued)
			Eventually(settled, 30*time.Second).Should(want, "iteration %d", iter)
			Consistently(func() int { return len(f.ledger()) }, 3*time.Second).Should(Equal(1), "iteration %d", iter)
			Expect(settled()).To(want)
			approved := 0
			for _, rr := range rrs {
				if f.authorized(rr).Allowed {
					approved++
				}
			}
			Expect(approved).To(Equal(1), "iteration %d", iter)
		}
	})
})

// startManager runs both reconcilers in a real controller-runtime manager
// (cached client, watches, workqueue), stopped when the spec ends. Several
// managers in one process model several operator replicas.
func startManager(f *fixture) {
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme.Scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Controller:             config.Controller{SkipNameValidation: new(true)},
	})
	Expect(err).NotTo(HaveOccurred())
	store := &reservation.Store{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient()}
	Expect((&ReleaseRequestReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
		Clock: f.clk, Recorder: f.events, Store: store, Backoff: testBackoff}).SetupWithManager(mgr)).To(Succeed())
	Expect((&CapacityPolicyReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Clock: f.clk,
		Recorder: f.events, Store: store, Backoff: testBackoff}).SetupWithManager(mgr)).To(Succeed())
	mctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer GinkgoRecover()
		defer close(done)
		Expect(mgr.Start(mctx)).To(Succeed())
	}()
	DeferCleanup(func() { stop(); <-done })
}

// applyClusterRole creates (or keeps) a ClusterRole from a generated YAML file.
func applyClusterRole(path string) {
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	var role rbacv1.ClusterRole
	Expect(utilyaml.Unmarshal(data, &role)).To(Succeed())
	Expect(role.Name).NotTo(BeEmpty(), path)
	if err := k8sClient.Create(ctx, &role); !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
}

// userClient returns a client authenticated as a new envtest user.
func userClient(name string) client.Client {
	u, err := testEnv.AddUser(envtest.User{Name: name}, nil)
	Expect(err).NotTo(HaveOccurred())
	c, err := client.New(u.Config(), client.Options{Scheme: k8sClient.Scheme()})
	Expect(err).NotTo(HaveOccurred())
	return c
}
