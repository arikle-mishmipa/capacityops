/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// changeTemplate makes one pod-template change of ns/name as client c (a
// user, FluxCD or kubectl alike). It retries only optimistic-concurrency
// conflicts and returns the admission answer.
func changeTemplate(c client.Client, ns, name, value string, opts ...client.UpdateOption) error {
	for range 10 {
		var d appsv1.Deployment
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &d); err != nil {
			return err
		}
		if d.Spec.Template.Annotations == nil {
			d.Spec.Template.Annotations = map[string]string{}
		}
		d.Spec.Template.Annotations["example.com/revision"] = value
		err := c.Update(ctx, &d, opts...)
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("too many conflicts")
}

// expectLocked asserts the revision lock refuses a template change (allowing
// for the API server's policy and parameter informers to catch up).
func expectLocked(ns, name string) {
	GinkgoHelper()
	Eventually(func() error {
		return changeTemplate(k8sClient, ns, name, fmt.Sprintf("probe-%d", time.Now().UnixNano()))
	}).WithTimeout(10 * time.Second).Should(MatchError(ContainSubstring("revision lock")))
}

// expectUnlocked asserts a template change is admitted.
func expectUnlocked(ns, name string) {
	GinkgoHelper()
	Eventually(func() error {
		return changeTemplate(k8sClient, ns, name, fmt.Sprintf("free-%d", time.Now().UnixNano()))
	}).WithTimeout(10 * time.Second).Should(Succeed())
}

func greenOf(f *flaggerFixture) *appsv1.Deployment {
	var d appsv1.Deployment
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: "app"}, &d)).To(Succeed())
	return &d
}

// grantRBAC gives user update on CapacityPolicies and, when withBreakGlass,
// "create breakglasses" in namespace ns (the chart's break-glass ClusterRole).
func grantRBAC(user, ns string, withBreakGlass bool) {
	GinkgoHelper()
	cr := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "policy-editor-" + user},
		Rules: []rbacv1.PolicyRule{{APIGroups: []string{"capacity.capacityops.io"}, Resources: []string{"capacitypolicies"},
			Verbs: []string{"get", "list", "update", "patch"}}}}
	Expect(k8sClient.Create(ctx, cr)).To(Succeed())
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "policy-editor-" + user},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: cr.Name},
		Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: user}}}
	Expect(k8sClient.Create(ctx, crb)).To(Succeed())
	DeferCleanup(func() {
		Expect(k8sClient.Delete(ctx, crb)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cr)).To(Succeed())
	})
	if withBreakGlass {
		rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "breakglass-" + user, Namespace: ns},
			RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "capacityops-breakglass"},
			Subjects: []rbacv1.Subject{{Kind: "User", APIGroup: "rbac.authorization.k8s.io", Name: user}}}
		Expect(k8sClient.Create(ctx, rb)).To(Succeed())
	}
}

// addGrant adds a break-glass grant to the fixture's policy as client c.
func addGrant(c client.Client, f *flaggerFixture, g capacityv1alpha1.BreakGlassGrant) error {
	for range 10 {
		var p capacityv1alpha1.CapacityPolicy
		if err := c.Get(ctx, client.ObjectKey{Name: f.policy}, &p); err != nil {
			return err
		}
		p.Spec.BreakGlass = append(p.Spec.BreakGlass, g)
		err := c.Update(ctx, &p)
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("too many conflicts")
}

// startRollout approves the canary's release through the gate and lets
// Flagger start it with Green running; it returns the request and Green's pods.
func startRollout(f *flaggerFixture, green *appsv1.Deployment) (*capacityv1alpha1.ReleaseRequest, []*corev1.Pod) {
	GinkgoHelper()
	expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
	var rr *capacityv1alpha1.ReleaseRequest
	for _, r := range f.requests() {
		if !r.Status.Phase.IsTerminal() {
			rr = &r
		}
	}
	Expect(rr).NotTo(BeNil())
	f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
	rr = f.settle(rr)
	Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
	f.settleDeployment(green, 2)
	pods := f.runPods(green, 2)
	f.settle(rr)
	return rr, pods
}

var _ = Describe("Revision lock, status integrity and break-glass (Phase E)", Ordered, func() {
	BeforeAll(func() {
		installCanaryCRD()
		installChartAdmission()
	})

	It("E01, E07, E08, E04, E05, E03: the approved revision is locked in place before the gate answers 200, "+
		"scaling and promotion pass, and the lock lifts when the release ends", func() {
		f, green, primary := flaggerApp("2", nil)
		asOperator(f)

		By("E01: the gate answers 200 only after the lock is confirmed; a V3 template change is refused at once")
		expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
		rr := f.only()
		Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationReserved))
		err := changeTemplate(k8sClient, f.ns, "app", "v3")
		Expect(err).To(HaveOccurred(), "the lock must be in force when the gate answers 200")
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), err.Error())
		Expect(err.Error()).To(ContainSubstring("revision lock"))
		Expect(reservation.RevisionOf(greenOf(f))).To(Equal(rr.Spec.ExpectedIdentity))

		By("E07: deleting the target, and a server-side apply of a new template, are refused too")
		err = k8sClient.Delete(ctx, greenOf(f))
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "delete: %v", err)
		applied := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: f.ns},
			Spec:       appsv1.DeploymentSpec{Selector: green.Spec.Selector, Template: appTemplate("app", "300m")}}
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(applied)
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Apply(ctx, client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: raw}),
			client.FieldOwner("flux-kustomize"), client.ForceOwnership)
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "apply: %v", err)

		By("E08: metadata labels and annotations, including a fake break-glass annotation, do not unlock it")
		Eventually(func() error {
			d := greenOf(f)
			d.Labels = map[string]string{"app": "app", "capacityops.io/unlocked": "true"}
			d.Annotations = map[string]string{"capacityops.io/break-glass": "true", "fluxcd.io/ignore": "true"}
			return k8sClient.Update(ctx, d)
		}).Should(Succeed())
		expectLocked(f.ns, "app")

		By("E04: scaling the target, its scale subresource and its status are never evaluated")
		Eventually(func() error {
			d := greenOf(f)
			d.Spec.Replicas = new(int32(1))
			return k8sClient.Update(ctx, d)
		}).Should(Succeed())
		scale := &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: f.ns},
			Spec: autoscalingv1.ScaleSpec{Replicas: 0}}
		Expect(k8sClient.SubResource("scale").Update(ctx, greenOf(f), client.WithSubResourceBody(scale))).To(Succeed())
		f.settleDeployment(green, 0)

		By("the rollout runs; the production template (Flagger's promotion) is not locked (E05)")
		f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		f.settleDeployment(green, 2)
		greenPods := f.runPods(green, 2)
		f.settle(rr)
		expectLocked(f.ns, "app")
		expectStatus(f.call(f.h, flagger.StagePromotion), http.StatusOK, "approved")
		oldPrimary := &corev1.PodList{}
		Expect(k8sClient.List(ctx, oldPrimary, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
		f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
		f.promote()
		f.runPods(primary, 2)
		f.settle(rr)

		By("E03: once the release is Completed and its entry released, the next revision is admitted")
		olds := make([]*corev1.Pod, 0, len(oldPrimary.Items))
		for i := range oldPrimary.Items {
			olds = append(olds, &oldPrimary.Items[i])
		}
		f.deletePods(olds, "")
		f.deletePods(greenPods, "")
		f.settleDeployment(green, 0)
		f.settleDeployment(primary, 2)
		f.setCanary(flagger.PhaseSucceeded, f.clk.Now().Add(3*time.Second))
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted))
		Expect(entryOf(rr)).To(BeNil())
		expectUnlocked(f.ns, "app")
	})

	It("E06: a Flagger rollback is not blocked, and the lock lifts once the failed release ends", func() {
		f, green, _ := flaggerApp("2", nil)
		asOperator(f)
		rr, pods := startRollout(f, green)
		expectLocked(f.ns, "app")

		By("Flagger fails the analysis and scales Green to zero (a replicas change: admitted)")
		f.setCanary(flagger.PhaseFailed, f.clk.Now().Add(2*time.Second))
		f.settleDeployment(green, 0)
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseFailed))
		Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationReleasing), "still counted while Green's pods run")

		By("a Releasing entry no longer locks: the fix-forward revision is admitted")
		expectUnlocked(f.ns, "app")
		f.deletePods(pods, "")
		f.settle(rr)
		Expect(entryOf(rr)).To(BeNil())
	})

	It("E09: concurrent template changes racing the approval: 200 is given only for the revision locked in place", func() {
		f, green, _ := flaggerApp("4", nil)
		asOperator(f)
		var stop atomic.Bool
		var admitted, refused atomic.Int64
		var wg sync.WaitGroup
		writer := impersonating("flux-kustomize-controller", "system:masters")
		for w := range 3 {
			wg.Go(func() {
				for i := 0; !stop.Load(); i++ {
					err := changeTemplate(writer, f.ns, "app", fmt.Sprintf("w%d-%d", w, i))
					switch {
					case err == nil:
						admitted.Add(1)
					case apierrors.IsForbidden(err):
						refused.Add(1)
					}
					// Three writers, about ten changes a second: faster than a GitOps
					// controller, slow enough that a decision (tens of ms) can
					// complete between two of them. Faster churn only makes
					// every attempt Superseded (never a wrong approval).
					time.Sleep(300 * time.Millisecond)
				}
			})
		}
		var approved *capacityv1alpha1.ReleaseRequest
		for attempt := 0; attempt < 200 && approved == nil; attempt++ {
			r := f.call(f.h, flagger.StageRollout)
			GinkgoWriter.Printf("E09 attempt %d: %d %s\n", attempt, r.Status, r.Text)
			if r.Status == http.StatusOK {
				for _, rr := range f.requests() {
					if e := entryOf(&rr); e != nil && !rr.Status.Phase.IsTerminal() {
						approved = &rr
					}
				}
				Expect(approved).NotTo(BeNil(), r.Text)
				break
			}
			for _, rr := range f.requests() { // supersede the requests the writers overtook
				if !rr.Status.Phase.IsTerminal() {
					f.settle(&rr)
				}
			}
		}
		Expect(approved).NotTo(BeNil(), "the gate never approved while the writers ran")
		time.Sleep(300 * time.Millisecond) // the writers keep trying against the lock
		stop.Store(true)
		wg.Wait()
		AddReportEntry("E09 template writes", fmt.Sprintf("admitted %d, refused by the lock %d", admitted.Load(), refused.Load()))
		Expect(refused.Load()).To(BeNumerically(">", 0))
		Expect(reservation.RevisionOf(greenOf(f))).To(Equal(approved.Spec.ExpectedIdentity),
			"after a 200 the live template must be the approved revision")

		By("ten simultaneous changes against the lock are all refused")
		var wg2 sync.WaitGroup
		var ok atomic.Int64
		for i := range 10 {
			wg2.Go(func() {
				if changeTemplate(writer, f.ns, "app", fmt.Sprintf("burst-%d", i)) == nil {
					ok.Add(1)
				}
			})
		}
		wg2.Wait()
		Expect(ok.Load()).To(BeZero())
		Expect(reservation.RevisionOf(greenOf(f))).To(Equal(approved.Spec.ExpectedIdentity))
		_ = green
	})

	It("E22: a mid-rollout change of storage references (or any mount) is refused by the lock", func() {
		f, green, _ := flaggerApp("2", nil)
		asOperator(f)
		startRollout(f, green)
		claimCSI(f.ns, "data", []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, "handle-e22")
		err := func() error {
			d := greenOf(f)
			mountClaim("data", false)(&d.Spec.Template)
			return k8sClient.Update(ctx, d)
		}()
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("revision lock"))
	})

	It("E26: unmanaged namespaces are unaffected; excluded system namespaces are never locked", func() {
		f, rr := standard("2")
		f.r = f.reconciler(operatorClient())
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		expectLocked(f.ns, "app")

		By("a namespace no policy selects: template changes and deletion pass")
		free := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "unmanaged-"}}
		Expect(k8sClient.Create(ctx, free)).To(Succeed())
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: free.Name},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "app"}},
				Template: appTemplate("app", "100m")}}
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
		Expect(changeTemplate(k8sClient, free.Name, "app", "x")).To(Succeed())
		Expect(k8sClient.Delete(ctx, d)).To(Succeed())

		By("kube-system is excluded even if a ledger entry named a Deployment there")
		sys := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "kube-system"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "app"}},
				Template: appTemplate("app", "100m")}}
		Expect(k8sClient.Create(ctx, sys)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, sys) })
		op := operatorClient()
		Eventually(func() error {
			var p capacityv1alpha1.CapacityPolicy
			if err := op.Get(ctx, client.ObjectKey{Name: f.policy}, &p); err != nil {
				return err
			}
			e := p.Status.Reservations[0].DeepCopy()
			e.ID, e.Request.Namespace, e.Request.UID = "kube-system-probe", "kube-system", "00000000-0000-0000-0000-000000000001"
			p.Status.Reservations = append(p.Status.Reservations, *e)
			return op.Status().Update(ctx, &p)
		}).Should(Succeed())
		time.Sleep(time.Second)
		Expect(changeTemplate(k8sClient, "kube-system", "app", "x")).To(Succeed())
		expectLocked(f.ns, "app")
	})

	It("E16, E35-gate: in an enforced namespace a Canary must call the gate; audit and unselected namespaces are free", func() {
		canaryWith := func(ns, name string, hooks []any) *unstructured.Unstructured {
			u := &unstructured.Unstructured{}
			u.SetGroupVersionKind(flagger.CanaryGVK)
			u.SetNamespace(ns)
			u.SetName(name)
			analysis := map[string]any{"interval": "10s", "threshold": int64(2), "iterations": int64(2)}
			if hooks != nil {
				analysis["webhooks"] = hooks
			}
			u.Object["spec"] = map[string]any{"provider": "kubernetes",
				"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": name},
				"service":   map[string]any{"port": int64(9898)}, "analysis": analysis}
			return u
		}
		refused := func(err error) {
			GinkgoHelper()
			Expect(apierrors.IsForbidden(err) || apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring("must call the CapacityOps gate"))
		}
		hook := func(typ, url string) map[string]any { return map[string]any{"name": typ, "type": typ, "url": url} }

		By("enforce mode, matchLabels selector: a Canary without the gate hooks is refused")
		f := newFlaggerFixture(nil)
		Eventually(func() error { return k8sClient.Create(ctx, canaryWith(f.ns, "bare", nil)) }).Should(Satisfy(func(err error) bool {
			return err != nil && apierrors.IsForbidden(err)
		}))
		refused(k8sClient.Create(ctx, canaryWith(f.ns, "bare", nil)))
		By("hooks pointing anywhere else are refused")
		refused(k8sClient.Create(ctx, canaryWith(f.ns, "elsewhere", []any{
			hook("confirm-rollout", "http://approve-everything.evil/gate/confirm-rollout"),
			hook("confirm-promotion", "http://approve-everything.evil/gate/confirm-promotion")})))
		By("only confirm-rollout is not enough: promotion must be gated too")
		refused(k8sClient.Create(ctx, canaryWith(f.ns, "half", []any{
			hook("confirm-rollout", "http://capacityops-gate.capacityops-system/gate/confirm-rollout")})))
		By("the gate under its full Service DNS name and port is accepted")
		long := "http://capacityops-gate.capacityops-system.svc.cluster.local:80/gate/"
		Expect(k8sClient.Create(ctx, canaryWith(f.ns, "fqdn", []any{
			hook("confirm-rollout", long+"confirm-rollout"), hook("confirm-promotion", long+"confirm-promotion")}))).To(Succeed())
		By("removing the hooks from a wired Canary is refused")
		f.canary()
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(flagger.CanaryGVK)
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: canaryName}, u)).To(Succeed())
		unstructured.RemoveNestedField(u.Object, "spec", "analysis", "webhooks")
		refused(k8sClient.Update(ctx, u))

		By("enforce mode, matchExpressions selector: the same rule applies")
		fx := newFlaggerFixture(func(s *capacityv1alpha1.CapacityPolicySpec) {
			// newFixture has just named the namespace ledger-<fixtureSeq>.
			s.NamespaceSelector = metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: nsLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{fmt.Sprintf("ledger-%d", fixtureSeq)}}}}
		})
		Eventually(func() error { return k8sClient.Create(ctx, canaryWith(fx.ns, "bare-expr", nil)) }).Should(Satisfy(func(err error) bool {
			return err != nil && apierrors.IsForbidden(err)
		}))
		refused(k8sClient.Create(ctx, canaryWith(fx.ns, "bare-expr", nil)))

		By("audit mode: no gate is required (audit never blocks)")
		fa := newFlaggerFixture(func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = capacityv1alpha1.ModeAudit })
		Expect(k8sClient.Create(ctx, canaryWith(fa.ns, "bare", nil))).To(Succeed())

		By("a namespace no policy selects: no gate is required")
		free := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "unmanaged-"}}
		Expect(k8sClient.Create(ctx, free)).To(Succeed())
		Expect(k8sClient.Create(ctx, canaryWith(free.Name, "bare", nil))).To(Succeed())

		By("an Active break-glass grant for the namespace lifts the requirement")
		grantRBAC("carol", f.ns, true)
		carol := impersonating("carol")
		Expect(addGrant(carol, f, capacityv1alpha1.BreakGlassGrant{
			Name: "hooks-down", Namespace: f.ns, Reason: "INC-77: gate outage, ship the fix", RequestedBy: "carol",
			ExpiresAt: metav1.NewTime(time.Now().Add(time.Hour).Truncate(time.Second))})).To(Succeed())
		Eventually(func() error { return k8sClient.Create(ctx, canaryWith(f.ns, "during-incident", nil)) }).Should(Succeed())
	})

	It("E16, C25: nobody but CapacityOps writes ledger or approval status, or creates Flagger requests; "+
		"the gate never trusts a request it did not create", func() {
		f, green, _ := flaggerApp("2", nil)
		op := asOperator(f)
		rr, _ := startRollout(f, green)

		By("a cluster administrator cannot manufacture approval or ledger state")
		cur := f.get(rr)
		cur.Status.Phase = capacityv1alpha1.PhaseApproved
		cur.Status.ReasonCode = "Manual"
		err := k8sClient.Status().Update(ctx, cur)
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("only CapacityOps writes"))
		p := f.getPolicy()
		p.Status.Reservations = nil
		err = k8sClient.Status().Update(ctx, p)
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)

		By("a user cannot create a Flagger-sourced request (the gate's own kind)")
		forged := &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "forged", Namespace: f.ns},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: "app"},
				Source: capacityv1alpha1.SourceFlagger, Flagger: &capacityv1alpha1.FlaggerReference{CanaryName: canaryName}}}
		err = k8sClient.Create(ctx, forged)
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)

		By("ordinary direct requests are still accepted (the guard expressions never fail on absent request fields)")
		direct := &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "direct", Namespace: f.ns},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: "app"}}}
		Expect(k8sClient.Create(ctx, direct)).To(Succeed())
		Expect(k8sClient.Delete(ctx, direct)).To(Succeed())

		By("the operator still can, and its status writes pass")
		Expect(op.Status().Update(ctx, f.get(rr))).To(Succeed())
		Expect(f.get(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
	})

	It("E17, E18, E19: break-glass needs explicit authorization, is scoped, keeps the reservation, and expires", func() {
		f, green, _ := flaggerApp("4", nil)
		asOperator(f)
		rr, _ := startRollout(f, green)
		expectLocked(f.ns, "app")
		other := f.deploy("other", new(int32(0)), "100m")
		otherRR := f.release("other-1", "other", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Baseline = nil })
		Expect(f.settle(otherRR).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		expectLocked(f.ns, "other")
		grant := func(user, workload string, ttl time.Duration) capacityv1alpha1.BreakGlassGrant {
			return capacityv1alpha1.BreakGlassGrant{Name: fmt.Sprintf("%s-%d", user, time.Now().UnixNano()%100000), Namespace: f.ns,
				Workload: workload, Reason: "INC-1234: production hotfix", RequestedBy: user,
				ExpiresAt: metav1.NewTime(time.Now().Add(ttl).Truncate(time.Second))}
		}

		By("E18: a policy editor without the break-glass permission is refused")
		grantRBAC("alice", f.ns, false)
		alice := impersonating("alice")
		err := addGrant(alice, f, grant("alice", "app", time.Hour))
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("may not create breakglasses"))

		By("E18: a permitted user cannot file a grant in someone else's name")
		grantRBAC("bob", f.ns, true)
		bob := impersonating("bob")
		err = addGrant(bob, f, grant("alice", "app", time.Hour))
		Expect(apierrors.IsForbidden(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("requestedBy must be the requesting user"))

		By("E17: an authorized, scoped grant lifts the lock for that workload only")
		g := grant("bob", "app", time.Hour)
		Expect(addGrant(bob, f, g)).To(Succeed())
		sweepPolicy(f.fixture)
		Expect(f.getPolicy().Status.BreakGlass).To(ContainElement(HaveField("State", capacityv1alpha1.BreakGlassActive)))
		Expect(f.events.has("BreakGlassActive")).To(BeTrue())
		expectLocked(f.ns, "other")
		expectUnlocked(f.ns, "app")

		By("E17: the overridden release is Superseded, the use is reported, and its reservation stays counted")
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseSuperseded))
		Expect(rr.Status.Reason).To(ContainSubstring("break-glass grant " + g.Name))
		Expect(f.events.has("BreakGlassUsed")).To(BeTrue())
		Expect(entryOf(rr)).NotTo(BeNil())
		Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationReleasing))

		By("E19: once the grant expires, the lock is back")
		bob2 := grant("bob", "other", 2*time.Hour)
		Expect(addGrant(bob, f, bob2)).To(Succeed())
		sweepPolicy(f.fixture)
		expectUnlocked(f.ns, "other")
		f.clk.SetTime(time.Now().Add(3 * time.Hour))
		sweepPolicy(f.fixture)
		Expect(f.getPolicy().Status.BreakGlass).To(ContainElement(
			And(HaveField("Name", bob2.Name), HaveField("State", capacityv1alpha1.BreakGlassExpired))))
		Expect(f.events.has("BreakGlassExpired")).To(BeTrue())
		otherRR2 := f.release("other-2", "other", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Baseline = nil })
		f.settle(otherRR)
		Expect(f.settle(otherRR2).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		expectLocked(f.ns, "other")

		By("E19: a grant asking for more than 24h is Invalid and not honored")
		long := grant("bob", "other", 48*time.Hour)
		Expect(addGrant(bob, f, long)).To(Succeed())
		sweepPolicy(f.fixture)
		Expect(f.getPolicy().Status.BreakGlass).To(ContainElement(
			And(HaveField("Name", long.Name), HaveField("State", capacityv1alpha1.BreakGlassInvalid))))
		expectLocked(f.ns, "other")
		_ = other
	})

	It("E20, E21: audit mode never locks, never reserves, and records the real terminal outcome, also after a restart", func() {
		f, green, primary := flaggerApp("2", func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = capacityv1alpha1.ModeAudit })
		asOperator(f)

		By("a successful audit rollout ends Completed")
		expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "audit mode")
		rr := f.only()
		Expect(entryOf(rr)).To(BeNil())
		f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		// E20: no lock in audit mode (a dry run, so the rollout is not superseded)
		Expect(changeTemplate(k8sClient, f.ns, "app", "audit-change", client.DryRunAll)).To(Succeed())
		f.settleDeployment(green, 2)
		greenPods := f.runPods(green, 2)
		f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
		f.settle(rr)
		f.deletePods(greenPods, "")
		f.settleDeployment(green, 0)
		f.settleDeployment(primary, 2)
		f.setCanary(flagger.PhaseSucceeded, f.clk.Now().Add(3*time.Second))
		f.r = f.reconciler(operatorClient()) // a restarted operator
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted))
		Expect(rr.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanarySucceeded))

		By("a failed audit rollout ends Failed")
		f.setTemplate("app", func(t *corev1.PodTemplateSpec) { t.Annotations = map[string]string{"rev": "2"} })
		// As with real Flagger, the previous rollout's end lies before the
		// new request (D31).
		f.setCanary(flagger.PhaseSucceeded, time.Now().Add(-2*time.Second))
		f.clk.SetTime(time.Now())
		time.Sleep(1100 * time.Millisecond)
		expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "audit mode")
		var open *capacityv1alpha1.ReleaseRequest
		for _, r := range f.requests() {
			if !r.Status.Phase.IsTerminal() {
				open = &r
			}
		}
		Expect(open).NotTo(BeNil())
		// Offsets of whole seconds beyond the request's creation second: Canary
		// times are compared at second precision (EndedAfter).
		f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(3*time.Second))
		f.settle(open)
		f.setCanary(flagger.PhaseFailed, f.clk.Now().Add(5*time.Second))
		open = f.settle(open)
		Expect(open.Status.Phase).To(Equal(capacityv1alpha1.PhaseFailed))
		Expect(open.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanaryFailed))
		Expect(entryOf(open)).To(BeNil())
	})

	It("E27: production recovery with an exhausted quota during an active reservation is not blocked by CapacityOps", func() {
		f, green, primary := flaggerApp("1500m", nil)
		asOperator(f)
		_, _ = startRollout(f, green)
		By("the quota is now full (production 500m + Green 500m + another 500m)")
		f.addUsed("compute", quantity("500m"), 1)

		By("restarting production (a template change of the primary) is admitted")
		Expect(changeTemplate(k8sClient, f.ns, "app-primary", "restartedAt-1")).To(Succeed())
		By("deleting a production pod is admitted; its replacement fits the quota the deletion freed")
		var pods corev1.PodList
		Expect(k8sClient.List(ctx, &pods, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
		f.deletePods([]*corev1.Pod{&pods.Items[0]}, "compute")
		f.runPods(primary, 1)
		By("scaling production up is admitted by CapacityOps (the quota, not CapacityOps, decides whether pods start)")
		Eventually(func() error {
			var d appsv1.Deployment
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(primary), &d); err != nil {
				return err
			}
			d.Spec.Replicas = new(int32(4))
			return k8sClient.Update(ctx, &d)
		}).Should(Succeed())
	})

	It("E30: repeated rollout cycles leave no lock and no reservation behind", func() {
		f, green, primary := flaggerApp("2", nil)
		asOperator(f)
		for cycle := range 3 {
			By(fmt.Sprintf("cycle %d", cycle+1))
			if cycle > 0 {
				expectUnlocked(f.ns, "app")
				f.clk.SetTime(time.Now())
				time.Sleep(1100 * time.Millisecond)
			}
			rr, greenPods := startRollout(f, green)
			expectLocked(f.ns, "app")
			oldPrimary := &corev1.PodList{}
			Expect(k8sClient.List(ctx, oldPrimary, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
			f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
			f.promote()
			f.runPods(primary, 2)
			f.settle(rr)
			olds := make([]*corev1.Pod, 0, len(oldPrimary.Items))
			for i := range oldPrimary.Items {
				olds = append(olds, &oldPrimary.Items[i])
			}
			f.deletePods(olds, "compute")
			f.deletePods(greenPods, "compute")
			f.settleDeployment(green, 0)
			f.settleDeployment(primary, 2)
			f.setCanary(flagger.PhaseSucceeded, f.clk.Now().Add(3*time.Second))
			rr = f.settle(rr)
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted))
			Expect(entryOf(rr)).To(BeNil())
		}
		Expect(f.ledger()).To(BeEmpty())
		expectUnlocked(f.ns, "app")
	})

	It("E16: a replayed confirm-rollout for the promoted revision reserves nothing; a revert after a failure still can", func() {
		f, green, primary := flaggerApp("2", nil)
		asOperator(f)
		rr, greenPods := startRollout(f, green)
		oldPrimary := &corev1.PodList{}
		Expect(k8sClient.List(ctx, oldPrimary, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
		f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
		f.promote()
		f.runPods(primary, 2)
		f.settle(rr)
		olds := make([]*corev1.Pod, 0, len(oldPrimary.Items))
		for i := range oldPrimary.Items {
			olds = append(olds, &oldPrimary.Items[i])
		}
		f.deletePods(olds, "compute")
		f.deletePods(greenPods, "compute")
		f.settleDeployment(green, 0)
		f.settleDeployment(primary, 2)
		f.setCanarySpecs(flagger.PhaseSucceeded, f.clk.Now().Add(3*time.Second), "h-v2", "h-v2")
		rr = f.settle(rr)
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted))
		Expect(f.ledger()).To(BeEmpty())

		By("a replay of the confirm-rollout call, from a verified caller, for the revision Flagger just promoted")
		for range 2 {
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusConflict, "already promoted")
		}
		Expect(f.requests()).To(HaveLen(1))
		Expect(f.ledger()).To(BeEmpty())
		expectUnlocked(f.ns, "app")

		By("after a later revision failed, rolling back to this revision is a new rollout and gets a new attempt")
		// Flagger wrote this status before it calls the gate again.
		f.setCanarySpecs(flagger.PhaseFailed, time.Now().Add(-2*time.Second), "h-v3", "h-v2")
		expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
		Expect(f.requests()).To(HaveLen(2))
		Expect(f.ledger()).To(HaveLen(1))
	})
})

var _ = Describe("Gate without the revision-lock policy (Phase E)", Ordered, func() {
	BeforeAll(func() {
		installCanaryCRD()
		installChartAdmission("admission.revisionLock=false")
	})

	It("E10: with lock confirmation configured but no lock policy, an enforce-mode approval is held (fail closed), "+
		"and audit mode is unaffected", func() {
		f, _, _ := flaggerApp("2", nil)
		asOperator(f)
		f.h.Lock.Attempts = 5
		r := f.call(f.h, flagger.StageRollout)
		expectStatus(r, http.StatusServiceUnavailable, "revision lock is not in force")
		rr := f.only()
		Expect(entryOf(rr)).NotTo(BeNil(), "the reservation is made; only the answer waits for the lock")

		a, _, _ := flaggerApp("2", func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = capacityv1alpha1.ModeAudit })
		asOperator(a)
		expectStatus(a.call(a.h, flagger.StageRollout), http.StatusOK, "audit mode")
	})
})
