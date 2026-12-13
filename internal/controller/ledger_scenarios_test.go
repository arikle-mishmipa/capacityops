/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Quota per scenario as in ledger_core_test.go: production 2 x 250m = 500m,
// one release peak 1000m (4 pods).
var _ = Describe("Ledger scenarios (Phase C)", func() {
	It("C06: a restart with several active reservations changes nothing and re-derives authorization (AT14, T09)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "5", "pods", "40"), rlist("requests.cpu", "1500m", "pods", "6"))
		rrs := make([]*capacityv1alpha1.ReleaseRequest, 0, 3)
		for _, app := range []string{"a", "b", "c"} {
			green := f.blueGreen(app, "250m")
			rr := f.settle(f.release(app+"-1", app, nil))
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), app)
			if app != "c" {
				f.runPods(green, 1)
				Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
			}
			rrs = append(rrs, rr)
		}
		Expect(f.ledger()).To(HaveLen(3))
		policyRV := f.getPolicy().ResourceVersion

		other, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		f.r = f.reconciler(other) // new process, no in-memory state
		for _, rr := range rrs {
			Expect(reconcileWith(f.r, rr)).To(Succeed())
			Expect(f.authorized(rr).Allowed).To(BeTrue(), rr.Name)
		}
		Expect(f.getPolicy().ResourceVersion).To(Equal(policyRV), "recovery rewrote nothing")
		ledger := f.ledger()
		states := make([]capacityv1alpha1.ReservationState, 0, len(ledger))
		for _, e := range ledger {
			states = append(states, e.State)
		}
		Expect(states).To(ConsistOf(capacityv1alpha1.ReservationActive, capacityv1alpha1.ReservationActive,
			capacityv1alpha1.ReservationReserved))
	})

	It("C10: a queued request is approved when the quota grows (AT11)", func() {
		f, rr := standard("1")
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		f.setHard("compute", rlist("requests.cpu", "2", "pods", "20"))
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(entryOf(got)).NotTo(BeNil())
	})

	It("C10b: a quota raise only in spec.hard is not counted until status.hard is synced (fail closed)", func() {
		f, rr := standard("1")
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		var q corev1.ResourceQuota
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: "compute"}, &q)).To(Succeed())
		q.Spec.Hard = rlist("requests.cpu", "2", "pods", "20")
		Expect(k8sClient.Update(ctx, &q)).To(Succeed())
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued), "admission still enforces status.hard = 1")
		f.setHard("compute", rlist("requests.cpu", "2", "pods", "20"))
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
	})

	It("C11: status that says Approved never authorizes without a ledger entry, and a newer revision supersedes", func() {
		f, rr := standard("1") // does not fit
		rr = f.settle(rr)
		forged := rr.DeepCopy()
		forged.Status.Phase = capacityv1alpha1.PhaseApproved
		forged.Status.Reservation = &capacityv1alpha1.Reservation{ID: "rr-forged", State: capacityv1alpha1.ReservationReserved}
		Expect(k8sClient.Status().Update(ctx, forged)).To(Succeed())
		Expect(f.authorized(forged).Allowed).To(BeFalse())
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(got.Status.Reservation).To(BeNil())
		Expect(f.events.has(capacityv1alpha1.ReasonApprovalWithoutLedger)).To(BeTrue())

		// Approve, then change the target's template: the old approval must not
		// carry over to the new revision.
		f.setHard("compute", rlist("requests.cpu", "2", "pods", "20"))
		approved := f.settle(rr)
		Expect(approved.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		var target = f.getDeployment("app")
		target.Spec.Template.Spec.Containers[0].Image = "example.invalid/app:2"
		Expect(k8sClient.Update(ctx, target)).To(Succeed())
		Expect(f.authorized(approved).Allowed).To(BeFalse(), "the entry is for the previous revision")
		got = f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseSuperseded))
		Expect(entryOf(got)).To(BeNil(), "no pod of the superseded revision existed, so it was released at once")
	})

	It("C12: a request recreated with the same name gets a new entry; the old one is released by the sweeper", func() {
		f, rr := standard("2")
		old := f.settle(rr)
		Expect(entryOf(old)).NotTo(BeNil())
		Expect(k8sClient.Delete(ctx, old)).To(Succeed())
		again := f.release("app-1", "app", nil)
		Expect(again.UID).NotTo(Equal(old.UID))
		got := f.settle(again)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued),
			"the orphaned entry still counts until cleanup is verified")
		Expect(got.Status.ReasonCode).To(Equal("InsufficientQuota"))
		sweepPolicy(f)
		Expect(f.ledger()).To(BeEmpty(), "orphan without pods released")
		got = f.settle(again)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(entryOf(got).ID).To(Equal(reservation.EntryID(again.UID)))
	})

	It("deleting a request with an active reservation releases it only after its pods are gone", func() {
		f, rr := standard("2")
		green := f.getDeployment("app")
		rr = f.settle(rr)
		pods := f.runPods(green, 2)
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		Expect(k8sClient.Delete(ctx, rr)).To(Succeed())
		sweepPolicy(f)
		Expect(f.ledger()).To(HaveLen(1))
		Expect(f.ledger()[0].State).To(Equal(capacityv1alpha1.ReservationReleasing))
		Expect(f.ledger()[0].ReleaseReason).To(Equal("RequestDeleted"))
		f.deletePods(pods, "compute")
		sweepPolicy(f)
		Expect(f.ledger()).To(HaveLen(1), "Green is gone but the baseline has not been observed at rest")
		f.settleDeployment(f.getDeployment("app-primary"), 2)
		sweepPolicy(f)
		Expect(f.ledger()).To(BeEmpty())
	})

	It("C13: policy changes revoke unclaimed approvals that no longer fit, keep active ones, and audit withdraws", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "3", "pods", "40"), rlist("requests.cpu", "1500m", "pods", "6"))
		greenA := f.blueGreen("a", "250m")
		f.blueGreen("b", "250m")
		f.blueGreen("c", "250m")
		hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "c-primary", Namespace: f.ns},
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: new(int32(1)), MaxReplicas: 10,
				ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "c-primary"}}}
		Expect(k8sClient.Create(ctx, hpa)).To(Succeed())
		ra := f.settle(f.release("a-1", "a", nil))
		Expect(ra.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), ra.Status.Reason)
		f.runPods(greenA, 1)
		Expect(f.settle(ra).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		// used 1750m (3 primaries + 1 Green pod), a outstanding 750m, NextScaleUp on
		// c-primary (2 -> 4) protects 500m: 3 - 1.75 - 0.75 - 0.5 = 0 left; b needs 1000m.
		rb := f.settle(f.release("b-1", "b", nil))
		Expect(rb.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))

		f.setHard("compute", rlist("requests.cpu", "5", "pods", "40"))
		Expect(f.settle(rb).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		gen := f.getPolicy().Generation

		// Stricter protection: MaxReplicas protects 8 c-primary pods (2000m).
		// a (active): 5 - 1.75 - 1 (b) - 2 - 0.75 < 0: conflict, but kept.
		// b (unclaimed): 5 - 1.75 - 0.75 (a) - 2 - 1 < 0: revoked.
		p := f.getPolicy()
		p.Spec.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionMaxReplicas}
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		Expect(f.getPolicy().Generation).To(BeNumerically(">", gen))
		Expect(f.authorized(ra).Allowed).To(BeFalse(), "entries of the old generation authorize nothing until revalidated")
		gotA := f.settle(ra)
		Expect(gotA.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying), "an active rollout keeps its reservation")
		Expect(cond(gotA, capacityv1alpha1.ConditionCapacityConflict).Status).To(BeEquivalentTo("True"))
		Expect(entryOf(gotA).PolicyGeneration).To(Equal(f.getPolicy().Generation))
		Expect(f.authorized(gotA).Allowed).To(BeTrue())
		gotB := f.settle(rb)
		Expect(gotB.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued), "unclaimed approval revoked")
		Expect(gotB.Status.ReasonCode).To(Equal("InsufficientQuota"))
		Expect(entryOf(gotB)).To(BeNil())
		Expect(f.events.has(capacityv1alpha1.ReasonApprovalRevoked)).To(BeTrue())

		// Back to the default protection, then audit: an unclaimed entry is withdrawn.
		p = f.getPolicy()
		p.Spec.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionNextScaleUp}
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		Expect(f.settle(rb).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		p = f.getPolicy()
		p.Spec.Mode = capacityv1alpha1.ModeAudit
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		gotB = f.settle(rb)
		Expect(gotB.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(gotB.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonAuditMode))
		Expect(entryOf(gotB)).To(BeNil())
		Expect(entryOf(f.get(ra))).NotTo(BeNil(), "the active entry stays until cleanup is verified")
	})

	It("C13b: deleting a policy keeps its ledger (finalizer) until every reservation is released", func() {
		f, rr := standard("2")
		rr = f.settle(rr)
		green := f.getDeployment("app")
		pods := f.runPods(green, 1)
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		Expect(f.getPolicy().Finalizers).To(ContainElement(reservation.LedgerFinalizer))
		Expect(k8sClient.Delete(ctx, f.getPolicy())).To(Succeed())
		sweepPolicy(f)
		p := f.getPolicy()
		Expect(p.DeletionTimestamp).NotTo(BeNil())
		Expect(p.Status.Reservations).To(HaveLen(1))
		Expect(p.Status.Reservations[0].ReleaseReason).To(Equal("PolicyDeleted"))
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		Expect(f.authorized(got).Allowed).To(BeFalse(), "no governing policy any more")
		f.deletePods(pods, "compute")
		f.settleDeployment(f.getDeployment("app-primary"), 2)
		sweepPolicy(f)
		Eventually(func() bool {
			var gone capacityv1alpha1.CapacityPolicy
			return client.IgnoreNotFound(k8sClient.Get(ctx, client.ObjectKey{Name: f.policy}, &gone)) == nil &&
				k8sClient.Get(ctx, client.ObjectKey{Name: f.policy}, &gone) != nil
		}).Should(BeTrue(), "finalizer removed once the ledger is empty")
		got = f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted), got.Status.Reason)
		Expect(f.authorized(got).Allowed).To(BeFalse())
	})

	It("C14: unmanaged consumption revokes an unclaimed approval and flags an active one (AT20, T15)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "3", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
		greenA := f.blueGreen("a", "250m")
		f.blueGreen("b", "250m")
		ra := f.settle(f.release("a-1", "a", nil))
		f.runPods(greenA, 1)
		Expect(f.settle(ra).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		f.setHard("compute", rlist("requests.cpu", "4", "pods", "40"))
		rb := f.settle(f.release("b-1", "b", nil))
		Expect(rb.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		// Unmanaged pods take 1500m: used 1250m -> 2750m. a holds 750m: 4 - 2.75 - 0.75 = 0.5 < 1.
		f.addUsed("compute", quantity("1500m"), 6)
		gotB := f.settle(rb)
		Expect(gotB.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(gotB.Status.ReasonCode).To(Equal("InsufficientQuota"))
		Expect(entryOf(gotB)).To(BeNil())
		Expect(f.events.has(capacityv1alpha1.ReasonApprovalRevoked)).To(BeTrue())
		f.addUsed("compute", quantity("1"), 4) // more: now a's remaining need no longer fits either
		gotA := f.settle(ra)
		Expect(gotA.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying), "an active rollout is never revoked")
		Expect(cond(gotA, capacityv1alpha1.ConditionCapacityConflict).Status).To(BeEquivalentTo("True"))
		Expect(f.events.has(capacityv1alpha1.ReasonCapacityConflict)).To(BeTrue())
	})

	It("C15: audit mode reports but never writes the ledger or blocks (AT17, T20)", func() {
		f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = capacityv1alpha1.ModeAudit })
		f.quota("compute", rlist("requests.cpu", "1", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(rr.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonAuditMode))
		Expect(rr.Status.Decision).To(Equal(capacityv1alpha1.DecisionInsufficient))
		Expect(rr.Status.Mode).To(Equal(capacityv1alpha1.ModeAudit))
		Expect(cond(rr, capacityv1alpha1.ConditionCapacityAvailable).Status).To(BeEquivalentTo("False"))
		Expect(cond(rr, capacityv1alpha1.ConditionReserved).Status).To(BeEquivalentTo("False"))
		Expect(f.ledger()).To(BeEmpty())
		Expect(f.getPolicy().Finalizers).To(BeEmpty(), "audit never even adds the ledger finalizer")
		Expect(f.authorized(rr).Allowed).To(BeFalse(), "audit approvals are not ledger authorizations")
		Expect(f.events.has("CapacityViolation")).To(BeTrue())
	})

	DescribeTable("C16: Unknown and Unsupported never become enforce approvals",
		func(setup func(f *fixture), code string) {
			f := newFixture(nil)
			f.blueGreen("app", "250m")
			setup(f)
			rr := f.settle(f.release("app-1", "app", nil))
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
			Expect(rr.Status.ReasonCode).To(Equal(code))
			Expect(f.ledger()).To(BeEmpty())
		},
		Entry("unsynced limit (Unknown)", func(f *fixture) {
			q := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "compute", Namespace: f.ns},
				Spec: corev1.ResourceQuotaSpec{Hard: rlist("requests.cpu", "10")}}
			Expect(k8sClient.Create(ctx, q)).To(Succeed())
		}, "QuotaStatusUnknown"),
		Entry("unsupported quota resource (count/replicasets.apps)", func(f *fixture) {
			f.quota("compute", rlist("requests.cpu", "10", "count/replicasets.apps", "50"),
				rlist("requests.cpu", "0", "count/replicasets.apps", "2"))
		}, "UnsupportedConstraint"),
		Entry("missing target (Unknown)", func(f *fixture) {
			Expect(k8sClient.Delete(ctx, f.getDeployment("app"))).To(Succeed())
		}, capacityv1alpha1.ReasonTargetNotFound),
	)

	It("C17: CPU fits but memory does not (AT3)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "10", "requests.memory", "300Mi", "pods", "20"),
			rlist("requests.cpu", "500m", "requests.memory", "128Mi", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(rr.Status.LimitingConstraint.Resource).To(BeEquivalentTo("requests.memory"))
		Expect(f.ledger()).To(BeEmpty())
	})

	It("AT4: pod count exhaustion", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "10", "pods", "5"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(rr.Status.LimitingConstraint.Resource).To(BeEquivalentTo("pods"))
	})

	It("AT5: a namespace without ResourceQuota is approved with NoQuota and still reserved", func() {
		f := newFixture(nil)
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(cond(rr, capacityv1alpha1.ConditionCapacityAvailable).Reason).To(Equal("NoQuota"))
		Expect(entryOf(rr)).NotTo(BeNil())
	})

	It("C18: multiple overlapping quotas are each checked; the tighter one limits (AT6, T16)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "10", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.quota("team-cap", rlist("requests.cpu", "1200m"), rlist("requests.cpu", "500m"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(rr.Status.LimitingConstraint.Domain).To(Equal("ResourceQuota/" + f.ns + "/team-cap"))
		f.setHard("team-cap", rlist("requests.cpu", "1500m"))
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(entryOf(got).Domains).To(ConsistOf("ResourceQuota/"+f.ns+"/compute", "ResourceQuota/"+f.ns+"/team-cap"))
	})

	It("C19: two policies selecting one namespace make no reservation, and a binding change during admission withdraws the entry", func() {
		f, rr := standard("2")
		dup := &capacityv1alpha1.CapacityPolicy{ObjectMeta: metav1.ObjectMeta{Name: "dup-" + f.ns},
			Spec: capacityv1alpha1.CapacityPolicySpec{Mode: capacityv1alpha1.ModeEnforce,
				NamespaceSelector: metav1.LabelSelector{MatchLabels: map[string]string{nsLabel: f.ns}}}}
		Expect(k8sClient.Create(ctx, dup)).To(Succeed())
		DeferCleanup(deletePolicy, dup.Name)
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(got.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonPolicyConflict))
		Expect(f.ledger()).To(BeEmpty())
		sweepPolicy(f)
		Expect(condOf(f.getPolicy().Status.Conditions, ConditionNamespaceConflict).Status).To(BeEquivalentTo("True"))
		Expect(f.getPolicy().Status.ConflictingNamespaces).To(ContainElement(f.ns))

		// Only the original policy again; then relabel the namespace to the
		// second policy between the ledger write and the binding re-check.
		dup2 := &capacityv1alpha1.CapacityPolicy{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: dup.Name}, dup2)).To(Succeed())
		dup2.Spec.NamespaceSelector = metav1.LabelSelector{MatchLabels: map[string]string{nsLabel: "moved-" + f.ns}}
		Expect(k8sClient.Update(ctx, dup2)).To(Succeed())
		f.r.Store.Hooks.BeforeBindingValidation = func(context.Context, reservation.Mutation) error {
			f.r.Store.Hooks.BeforeBindingValidation = nil
			var ns corev1.Namespace
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: f.ns}, &ns)).To(Succeed())
			ns.Labels[nsLabel] = "moved-" + f.ns
			Expect(k8sClient.Update(ctx, &ns)).To(Succeed())
			return nil
		}
		_, err := f.r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rr)})
		Expect(err).NotTo(HaveOccurred())
		Expect(f.ledger()).To(BeEmpty(), "the entry written under the old binding was withdrawn")
		Expect(f.get(rr).Status.Phase).NotTo(Equal(capacityv1alpha1.PhaseApproved))
		got = f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(got.Status.Policy).To(Equal(dup.Name), "re-admitted under the new governing policy")
	})

	It("C20: strict FIFO: a small request does not overtake a blocked head; it advances on cancel or queue timeout", func() {
		f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.QueueTimeout = &metav1Duration{Duration: 10 * time.Minute}
		})
		f.quota("compute", rlist("requests.cpu", "2", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
		f.blueGreen("big", "500m") // peak 4 x 500m = 2 CPU: does not fit 1 CPU free
		f.blueGreen("small", "100m")
		big := f.settle(f.release("big-1", "big", nil))
		time.Sleep(1100 * time.Millisecond) // creation timestamps have 1s resolution
		f.clk.Step(5 * time.Minute)
		small := f.settle(f.release("small-1", "small", nil))
		Expect(big.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(small.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(small.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonQueuedBehind))
		Expect(*small.Status.QueuePosition).To(Equal(int32(2)))
		Expect(small.Status.Decision).To(Equal(capacityv1alpha1.DecisionFits), "it would fit, but there is no backfill")

		f.clk.Step(6 * time.Minute) // big queued 11m (> 10m), small 6m
		big = f.settle(big)
		Expect(big.Status.Phase).To(Equal(capacityv1alpha1.PhaseFailed))
		Expect(big.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonQueueTimeout))
		Expect(f.settle(small).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
	})

	It("C20b: cancelling the head advances the queue", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
		f.blueGreen("big", "500m")
		f.blueGreen("small", "100m")
		big := f.settle(f.release("big-1", "big", nil))
		time.Sleep(1100 * time.Millisecond)
		small := f.settle(f.release("small-1", "small", nil))
		Expect(small.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonQueuedBehind))
		big.Spec.Cancel = true
		Expect(k8sClient.Update(ctx, big)).To(Succeed())
		Expect(f.settle(big).Status.Phase).To(Equal(capacityv1alpha1.PhaseCancelled))
		Expect(f.settle(small).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
	})

	It("C21: reserved versus consumed: used + outstanding stays constant as pods appear (T07)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "4", "pods", "40"), rlist("requests.cpu", "1", "pods", "4"))
		greenA := f.blueGreen("a", "250m")
		f.blueGreen("b", "250m")
		ra := f.settle(f.release("a-1", "a", nil))
		observe := func() (used, reserved string) {
			rb := f.settle(f.release("probe-"+randSuffix(), "b", func(s *capacityv1alpha1.ReleaseRequestSpec) {
				s.Revision = "probe"
			}))
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, rb))).To(Succeed()) })
			for _, c := range rb.Status.Constraints {
				if c.Resource == corev1.ResourceRequestsCPU {
					used, reserved = c.Used.String(), c.Reserved.String()
				}
			}
			rb.Spec.Cancel = true
			Expect(k8sClient.Update(ctx, rb)).To(Succeed())
			f.settle(rb)
			return used, reserved
		}
		u, r := observe()
		Expect([]string{u, r}).To(Equal([]string{"1", "1"}), "before any pod: used 1, a reserves its peak 1")
		f.runPods(greenA, 2)
		Expect(f.settle(ra).Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		Expect(entryOf(ra).Outstanding[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("500m")))
		u, r = observe()
		Expect([]string{u, r}).To(Equal([]string{"1500m", "500m"}),
			"2 Green pods moved 500m from reserved to used: 2 CPU total, counted once")
	})

	It("C22: concurrent cancellation and approval always end Cancelled with no entry", func() {
		for iter := range 8 {
			f, rr := standard("2")
			var wg sync.WaitGroup
			wg.Go(func() {
				defer GinkgoRecover()
				for range 3 {
					Expect(reconcileWith(f.r, rr)).To(Succeed())
				}
			})
			wg.Go(func() {
				defer GinkgoRecover()
				Eventually(func() error {
					cur := f.get(rr)
					cur.Spec.Cancel = true
					return k8sClient.Update(ctx, cur)
				}).Should(Succeed())
			})
			wg.Wait()
			got := f.settle(rr)
			Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseCancelled), "iteration %d", iter)
			Expect(f.ledger()).To(BeEmpty(), "iteration %d", iter)
		}
	})

	It("C24: Green HPA growth is reported as unreserved; growth beyond the plan raises a capacity conflict", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "40"), rlist("requests.cpu", "500m", "pods", "2"))
		green := f.blueGreen("app", "250m")
		hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: f.ns},
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: new(int32(2)), MaxReplicas: 8,
				ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "app"}}}
		Expect(k8sClient.Create(ctx, hpa)).To(Succeed())
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(rr.Status.Findings).To(ContainElement(HaveField("Code", "CandidateHPAGrowthNotReserved")))
		// Green's HPA grows it to 6 pods (1500m), beyond the 2 the plan reserved.
		f.runPods(green, 6)
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		// Only the 2 planned Green pods offset the reservation; the promotion's
		// 2 pods (500m) stay outstanding however far Green's HPA grows.
		Expect(entryOf(got).Outstanding[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("500m")))
		Expect(got.Status.Findings).To(ContainElement(HaveField("Code", "CandidateBeyondPlan")))
		Expect(cond(got, capacityv1alpha1.ConditionCapacityConflict).Status).To(BeEquivalentTo("True"),
			"used 2 CPU = hard: the remaining promotion demand no longer fits")
	})

	It("AT7 / AT8: Green fits but HPA headroom or promotion does not", func() {
		f := newFixture(nil)
		// 1250m free: Green (500m) fits, Green + promotion (1000m) fits; NextScaleUp on the
		// production HPA (2 -> 4) protects 500m more, so 1500m is needed.
		f.quota("compute", rlist("requests.cpu", "1750m", "pods", "40"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "app-primary", Namespace: f.ns},
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MinReplicas: new(int32(2)), MaxReplicas: 8,
				ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "app-primary"}}}
		Expect(k8sClient.Create(ctx, hpa)).To(Succeed())
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued), rr.Status.Reason)
		Expect(rr.Status.ProtectedHeadroom[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("500m")))
	})
})

func (f *fixture) getDeployment(name string) *appsv1Deployment {
	var d appsv1Deployment
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: name}, &d)).To(Succeed())
	return &d
}

func condOf(cs []metav1.Condition, typ string) *metav1.Condition {
	for i := range cs {
		if cs[i].Type == typ {
			return &cs[i]
		}
	}
	return &metav1.Condition{}
}

var suffixSeq int

func randSuffix() string {
	suffixSeq++
	return time.Now().Format("150405") + "-" + string(rune('a'+suffixSeq%26))
}

var _ = context.Background
