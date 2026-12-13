/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Phase C core lifecycle. Quota per test: hard requests.cpu, pods 20; production
// (baseline) runs 2 pods x 250m = 500m. One BlueGreen release of 250m pods
// needs peak G + S = 4 pods = 1000m.
var _ = Describe("ReleaseRequest lifecycle and ledger (Phase C)", func() {
	It("approves a fitting release only through a ledger entry (AT1, AT18)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))

		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(rr.Status.Decision).To(Equal(capacityv1alpha1.DecisionFits))
		Expect(rr.Status.Reservation).NotTo(BeNil())
		Expect(rr.Status.Reservation.State).To(Equal(capacityv1alpha1.ReservationReserved))
		Expect(cond(rr, capacityv1alpha1.ConditionApproved).Status).To(BeEquivalentTo("True"))
		e := entryOf(rr)
		Expect(e).NotTo(BeNil())
		Expect(e.Request.UID).To(Equal(rr.UID))
		Expect(e.Identity.Revision).To(Equal(rr.Status.Identity.Revision))
		Expect(e.Peak[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("1")), "peak = G + S = 4 x 250m")
		Expect(e.Outstanding[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("1")))
		Expect(e.Domains).To(ConsistOf("ResourceQuota/" + f.ns + "/compute"))
		Expect(e.ExpiresAt).NotTo(BeNil())
		Expect(e.Evidence.Decision).To(Equal(capacityv1alpha1.DecisionFits))
		Expect(f.authorized(rr).Allowed).To(BeTrue())
		Expect(f.events.has("Reserved")).To(BeTrue())
	})

	It("queues an insufficient release without any ledger entry (AT2)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "1", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(rr.Status.ReasonCode).To(Equal("InsufficientQuota"))
		Expect(rr.Status.QueuedAt).NotTo(BeNil())
		Expect(entryOf(rr)).To(BeNil())
		Expect(f.authorized(rr).Allowed).To(BeFalse())
	})

	It("C01: two concurrent requests that fit alone but not together get exactly one reservation", func() {
		for iter := range 8 {
			f := newFixture(nil)
			f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "1", "pods", "4"))
			f.blueGreen("a", "250m")
			f.blueGreen("b", "250m")
			ra, rb := f.release("a-1", "a", nil), f.release("b-1", "b", nil)
			other, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			r2 := f.reconciler(other)
			var wg sync.WaitGroup
			for i := range 6 {
				for _, x := range []struct {
					r  *ReleaseRequestReconciler
					rr *capacityv1alpha1.ReleaseRequest
				}{{f.r, ra}, {r2, rb}, {r2, ra}, {f.r, rb}} {
					wg.Go(func() {
						defer GinkgoRecover()
						Expect(reconcileWith(x.r, x.rr)).To(Succeed(), "iteration %d/%d", iter, i)
					})
				}
			}
			wg.Wait()
			a, b := f.settle(ra), f.settle(rb)
			Expect(f.ledger()).To(HaveLen(1), "iteration %d", iter)
			phases := []capacityv1alpha1.ReleasePhase{a.Status.Phase, b.Status.Phase}
			Expect(phases).To(ConsistOf(capacityv1alpha1.PhaseApproved, capacityv1alpha1.PhaseQueued))
			loser := b
			if b.Status.Phase == capacityv1alpha1.PhaseApproved {
				loser = a
			}
			Expect(loser.Status.ReasonCode).To(Equal("InsufficientQuota"))
			Expect(f.authorized(a).Allowed).NotTo(Equal(f.authorized(b).Allowed))
		}
	})

	It("C03: repeated and concurrent reconciles of one request write one entry and then nothing", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.release("app-1", "app", nil)
		other, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		var wg sync.WaitGroup
		for i := range 10 {
			r := f.r
			if i%2 == 1 {
				r = f.reconciler(other)
			}
			wg.Go(func() { defer GinkgoRecover(); Expect(reconcileWith(r, rr)).To(Succeed()) })
		}
		wg.Wait()
		f.settle(rr)
		Expect(f.ledger()).To(HaveLen(1))
		policyRV, rrRV := f.getPolicy().ResourceVersion, f.get(rr).ResourceVersion
		for range 5 {
			Expect(reconcileWith(f.r, rr)).To(Succeed())
		}
		Expect(f.getPolicy().ResourceVersion).To(Equal(policyRV), "an idempotent reconcile writes no ledger change")
		Expect(f.get(rr).ResourceVersion).To(Equal(rrRV), "and no status change")
	})

	It("C04: a forced resourceVersion conflict re-reads the ledger and recomputes the decision", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.release("app-1", "app", nil)
		injected := false
		f.r.Store.Hooks.BeforeLedgerWrite = func(ctx context.Context, m reservation.Mutation) error {
			if injected || m.Op != reservation.OpUpsert {
				return nil
			}
			injected = true
			// A competing decider books 1 CPU in the same namespace first.
			var p capacityv1alpha1.CapacityPolicy
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: f.policy}, &p)).To(Succeed())
			rival := m.Entry.DeepCopy()
			rival.ID, rival.Request.UID, rival.Request.Name = "rr-rival", "rival", "rival"
			rival.Outstanding = rlist("requests.cpu", "1", "pods", "4")
			p.Status.Reservations = append(p.Status.Reservations, *rival)
			Expect(k8sClient.Status().Update(ctx, &p)).To(Succeed())
			return nil
		}
		got := f.settle(rr)
		Expect(injected).To(BeTrue())
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued),
			"the stale approval was not retried blindly: the fresh ledger counts the rival")
		Expect(got.Status.ReasonCode).To(Equal("InsufficientQuota"))
		Expect(f.ledger()).To(HaveLen(1))
		Expect(f.ledger()[0].ID).To(Equal("rr-rival"))
	})

	It("C05: a crash after the ledger write is completed by the next reconcile (restart)", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.release("app-1", "app", nil)
		crash := errors.New("simulated crash after ledger write")
		f.r.Store.Hooks.AfterLedgerWrite = func(context.Context, reservation.Mutation) error { return crash }
		Expect(reconcileWith(f.r, rr)).To(MatchError(crash))
		mid := f.get(rr)
		Expect(mid.Status.Phase).NotTo(Equal(capacityv1alpha1.PhaseApproved), "status was not written")
		Expect(entryOf(mid)).NotTo(BeNil(), "the ledger entry was written")
		Expect(f.authorized(mid).Allowed).To(BeTrue(), "the ledger, not the status, authorizes")

		other, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		f.r = f.reconciler(other) // a restarted process
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
		Expect(f.ledger()).To(HaveLen(1), "no duplicate entry")
		Expect(got.Status.Reservation.ID).To(Equal(reservation.EntryID(rr.UID)))
	})

	It("C07: cancellation releases an unused reservation, also after a crash mid-way", func() {
		f := newFixture(nil)
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(entryOf(rr)).NotTo(BeNil())
		rr.Spec.Cancel = true
		Expect(k8sClient.Update(ctx, rr)).To(Succeed())

		crash := errors.New("simulated crash during cancellation")
		f.r.Store.Hooks.AfterLedgerWrite = func(context.Context, reservation.Mutation) error { return crash }
		Expect(reconcileWith(f.r, rr)).To(MatchError(crash))
		Expect(entryOf(rr)).To(BeNil(), "the unused entry was removed")
		Expect(f.get(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), "status lags the ledger")
		Expect(f.authorized(rr).Allowed).To(BeFalse())

		f.r.Store.Hooks.AfterLedgerWrite = nil
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseCancelled))
		Expect(cond(got, capacityv1alpha1.ConditionReservationReleased).Status).To(BeEquivalentTo("True"))
		Expect(got.Status.Reservation).To(BeNil())
	})

	It("C08: an unused reservation expires at approvalTTL, also after a crash mid-way (AT15)", func() {
		f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.ApprovalTTL = &metav1Duration{Duration: 5 * time.Minute}
		})
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		Expect(rr.Status.ApprovalExpiresAt).NotTo(BeNil())
		f.clk.Step(4 * time.Minute)
		Expect(f.settle(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved), "not yet expired")
		f.clk.Step(2 * time.Minute)
		Expect(f.authorized(rr).Allowed).To(BeFalse(), "an expired entry authorizes nothing even before cleanup")

		crash := errors.New("simulated crash during expiration")
		f.r.Store.Hooks.AfterLedgerWrite = func(context.Context, reservation.Mutation) error { return crash }
		Expect(reconcileWith(f.r, rr)).To(MatchError(crash))
		Expect(entryOf(rr)).To(BeNil())
		f.r.Store.Hooks.AfterLedgerWrite = nil
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseExpired))
		Expect(got.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonApprovalExpired))
	})

	It("C09: an active (claimed) reservation never expires by time", func() {
		f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.ApprovalTTL = &metav1Duration{Duration: time.Minute}
		})
		f.quota("compute", rlist("requests.cpu", "2", "pods", "20"), rlist("requests.cpu", "500m", "pods", "2"))
		green := f.blueGreen("app", "250m")
		rr := f.settle(f.release("app-1", "app", nil))
		f.runPods(green, 1) // the rollout starts
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		e := entryOf(got)
		Expect(e.State).To(Equal(capacityv1alpha1.ReservationActive))
		Expect(e.ExpiresAt).To(BeNil())
		Expect(e.Outstanding[corev1.ResourceRequestsCPU]).To(BeComparableTo(quantity("750m")), "peak 1000m minus one running 250m pod")
		f.clk.Step(time.Hour)
		got = f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
		Expect(entryOf(got).State).To(Equal(capacityv1alpha1.ReservationActive))
		Expect(f.authorized(got).Allowed).To(BeTrue())
	})
})
