/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"net/http"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
)

// flaggerApp is one Flagger Blue/Green app: production (primary) runs 2 pods
// of 250m that envtest's real quota admission charges, Green is scaled to 0,
// and the canary's previous release Succeeded. Flagger starts Green at the
// primary's 2 replicas: G = 500m, S = 500m, peak = 1000m.
func flaggerApp(hardCPU string, mutate func(*capacityv1alpha1.CapacityPolicySpec)) (*flaggerFixture, *appsv1.Deployment, *appsv1.Deployment) {
	f := newFlaggerFixture(mutate)
	f.quota("compute", rlist("requests.cpu", hardCPU, "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
	green := f.blueGreen("app", "250m")
	var primary appsv1.Deployment
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: "app-primary"}, &primary)).To(Succeed())
	f.runPods(&primary, 2)
	f.settleDeployment(&primary, 2)
	f.canary()
	// The production ReplicaSet predates the release (second resolution).
	time.Sleep(1100 * time.Millisecond)
	f.clk.SetTime(time.Now())
	return f, green, &primary
}

func expectStatus(r flagger.Response, status int, contains string) {
	GinkgoHelper()
	Expect(r.Status).To(Equal(status), r.Text)
	Expect(r.Text).To(ContainSubstring(contains))
}

var _ = Describe("Flagger gate and lifecycle (Phase D)", Ordered, func() {
	It("AT19: without the Flagger CRD direct requests work, Flagger requests wait and the gate refuses", func() {
		// Another container may have just uninstalled the CRD (random container order).
		waitCanaryCRDGone()
		f, rr := standard("2")
		// A new process: its REST mapper has never seen the Canary kind.
		c := freshClient()
		f.r = f.reconciler(c)
		got := f.settle(rr)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))

		h := flagger.NewHandler(c, c, f.r, GinkgoLogr, 4)
		for _, st := range []flagger.Stage{flagger.StageRollout, flagger.StagePromotion} {
			r := h.Answer(ctx, st, flagger.Payload{Name: "app", Namespace: f.ns})
			expectStatus(r, http.StatusServiceUnavailable, "not installed")
		}
		r := h.Answer(ctx, flagger.StageRollback, flagger.Payload{Name: "app", Namespace: f.ns})
		Expect(r.Status).NotTo(Equal(http.StatusOK), "the rollback hook must never abort when it cannot evaluate")

		fl := f.release("fl-1", "app", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Source = capacityv1alpha1.SourceFlagger
			s.Flagger = &capacityv1alpha1.FlaggerReference{CanaryName: "app"}
		})
		got = f.settle(fl)
		Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
		Expect(got.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonFlaggerNotInstalled))
		Expect(entryOf(fl)).To(BeNil())
	})

	Context("with the Flagger v1.45.0 Canary CRD installed", Ordered, func() {
		BeforeAll(installCanaryCRD)

		It("AT12, R18: a successful rollout is gated, claimed at Progressing, promoted pods offset the reservation, and the entry is released", func() {
			f, green, primary := flaggerApp("2", nil)

			By("confirm-rollout approves and reserves; the request is bound to the live revision")
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			rr := f.only()
			Expect(rr.Spec.Source).To(Equal(capacityv1alpha1.SourceFlagger))
			Expect(rr.Spec.Target.UID).To(Equal(green.UID))
			Expect(rr.Spec.Baseline.UID).To(Equal(primary.UID))
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
			Expect(rr.Status.Storage).NotTo(BeNil())
			Expect(rr.Status.Storage.Decision).To(Equal(capacityv1alpha1.StorageNotApplicable), "S01: stateless")
			e := entryOf(rr)
			Expect(e).NotTo(BeNil())
			Expect(e.State).To(Equal(capacityv1alpha1.ReservationReserved))
			Expect(e.Outstanding.Cpu().String()).To(Equal("1"))
			Expect(e.AttributablePromotedPods).To(Equal(int32(2)))

			By("Flagger starts the rollout: the entry is claimed before any Green pod exists")
			f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
			expectStatus(f.call(f.h, flagger.StageRollback), http.StatusConflict, "no rollback")
			rr = f.settle(rr)
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseDeploying))
			e = entryOf(rr)
			Expect(e.State).To(Equal(capacityv1alpha1.ReservationActive))
			Expect(e.ClaimedAt).NotTo(BeNil())

			By("Green runs: its pods are in quota usage and leave the promotion outstanding")
			f.settleDeployment(green, 2)
			greenPods := f.runPods(green, 2)
			f.settle(rr)
			Expect(entryOf(rr).Outstanding.Cpu().String()).To(Equal("500m"))
			expectStatus(f.call(f.h, flagger.StagePromotion), http.StatusOK, "approved")

			By("promotion: the new primary pods offset the rest (no double count, R18)")
			oldPrimary := &corev1.PodList{}
			Expect(k8sClient.List(ctx, oldPrimary, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
			f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
			f.promote()
			f.runPods(primary, 2)
			f.settle(rr)
			Expect(entryOf(rr).Outstanding.Cpu().IsZero()).To(BeTrue(), "promoted pods must stop counting twice")

			By("finalising: Green back to zero, old production pods gone, canary Succeeded")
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
			Expect(rr.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanarySucceeded))
			Expect(entryOf(rr)).To(BeNil())
			Expect(f.events.has(capacityv1alpha1.ReasonCanarySucceeded)).To(BeTrue())
		})

		It("AT12b: a revision pushed right after the promotion leaves the promoted request Completed, not Superseded (Kind run 3)", func() {
			f, green, primary := flaggerApp("2", nil)
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			rr := f.only()
			f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
			f.settleDeployment(green, 2)
			greenPods := f.runPods(green, 2)
			f.settle(rr)

			By("Flagger promotes: CapacityOps records that it saw this revision promoted")
			oldPrimary := &corev1.PodList{}
			Expect(k8sClient.List(ctx, oldPrimary, client.InNamespace(f.ns), client.MatchingLabels{"app": "app-primary"})).To(Succeed())
			f.setCanary(flagger.PhasePromoting, f.clk.Now().Add(2*time.Second))
			f.promote()
			f.runPods(primary, 2)
			rr = f.settle(rr)
			Expect(conditionTrue(rr.Status.Conditions, capacityv1alpha1.ConditionPromoted)).To(BeTrue())

			By("the canary succeeds and a new revision lands before the next reconcile")
			f.setCanary(flagger.PhaseSucceeded, f.clk.Now().Add(3*time.Second))
			f.setTemplate("app", func(t *corev1.PodTemplateSpec) {
				t.Spec.Containers[0].Env = append(t.Spec.Containers[0].Env, corev1.EnvVar{Name: "RELEASE", Value: "next"})
			})
			rr = f.settle(rr)
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseCompleted))
			Expect(rr.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanarySucceeded))
			Expect(rr.Status.Reason).To(ContainSubstring("since moved to"))

			By("Green's pods still run, so the entry is Releasing until they are gone")
			Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationReleasing))
			olds := make([]*corev1.Pod, 0, len(oldPrimary.Items))
			for i := range oldPrimary.Items {
				olds = append(olds, &oldPrimary.Items[i])
			}
			f.deletePods(olds, "")
			f.deletePods(greenPods, "")
			f.settleDeployment(green, 0)
			f.settleDeployment(primary, 2)
			rr = f.settle(rr)
			Expect(entryOf(rr)).To(BeNil())
		})

		It("AT13: a failed rollout is reported as Failed and its reservation is held until Green's pods are gone (E10)", func() {
			f, green, _ := flaggerApp("2", nil)
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			rr := f.only()
			f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
			f.settleDeployment(green, 2)
			pods := f.runPods(green, 2)
			f.settle(rr)

			f.setCanary(flagger.PhaseFailed, f.clk.Now().Add(2*time.Second))
			rr = f.settle(rr)
			Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseFailed))
			Expect(rr.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanaryFailed))
			e := entryOf(rr)
			Expect(e).NotTo(BeNil(), "Green still runs: the reservation must not be released")
			Expect(e.State).To(Equal(capacityv1alpha1.ReservationReleasing))

			f.deletePods(pods, "")
			f.settleDeployment(green, 0)
			rr = f.settle(rr)
			Expect(entryOf(rr)).To(BeNil())
			Expect(cond(rr, capacityv1alpha1.ConditionReservationReleased).Status).To(Equal(metav1.ConditionTrue))
		})

		It("AT16, D11: a revision pushed mid-rollout supersedes the old request, and the rollback hook, when Flagger reaches it (only once Green is ready: Kind K06), aborts it when it is not authorized", func() {
			f, green, primary := flaggerApp("2", nil)
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			old := f.only()
			f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
			f.settleDeployment(green, 2)
			f.runPods(green, 2)
			f.settle(old)

			By("a bigger revision c lands on Green; Flagger does not call confirm-rollout again (E7)")
			f.setTemplate("app", func(t *corev1.PodTemplateSpec) {
				t.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = quantity("900m")
			})
			got := f.settle(old)
			Expect(got.Status.Phase).To(Equal(capacityv1alpha1.PhaseSuperseded))
			Expect(entryOf(old).State).To(Equal(capacityv1alpha1.ReservationReleasing), "Green's b pods still run")

			By("the rollback hook evaluates c: it does not fit, so the rollout is aborted (enforce)")
			r := f.call(f.h, flagger.StageRollback)
			expectStatus(r, http.StatusOK, "rollback")
			rrs := f.requests()
			Expect(rrs).To(HaveLen(2))
			var c *capacityv1alpha1.ReleaseRequest
			for i := range rrs {
				if rrs[i].UID != old.UID {
					c = &rrs[i]
				}
			}
			Expect(c.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
			Expect(entryOf(c)).To(BeNil())
			var p appsv1.Deployment
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(primary), &p)).To(Succeed())
			Expect(p.Spec.Template.Spec.Containers[0].Resources.Requests.Cpu().String()).To(Equal("250m"), "production is never touched")
			Expect(c.Annotations).To(HaveKeyWithValue(flagger.CreatedByAnnotation, string(flagger.StageRollback)))

			By("Flagger fails the canary in the same second: c is abandoned, ends, and never reserves or locks")
			f.setCanary(flagger.PhaseFailed, c.CreationTimestamp.Time)
			gotC := f.settle(c)
			Expect(gotC.Status.Phase).To(Equal(capacityv1alpha1.PhaseFailed))
			Expect(gotC.Status.ReasonCode).To(Equal(capacityv1alpha1.ReasonCanaryFailed))
			Expect(entryOf(gotC)).To(BeNil())

			By("in audit mode the rollback hook never aborts")
			Eventually(func() error {
				pol := f.getPolicy()
				pol.Spec.Mode = capacityv1alpha1.ModeAudit
				return k8sClient.Update(ctx, pol)
			}).Should(Succeed())
			Expect(f.call(f.h, flagger.StageRollback).Status).To(Equal(http.StatusConflict))
		})

		It("E14b, T14, T15: confirm-promotion holds a promotion that no longer fits, keeps the reservation, and resumes when capacity returns", func() {
			f, green, _ := flaggerApp("1500m", nil) // exactly baseline 500m + peak 1000m
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			rr := f.only()
			f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
			f.settleDeployment(green, 2)
			f.runPods(green, 2)
			f.settle(rr)

			By("an unmanaged pod takes 250m of the capacity reserved for the promotion")
			intruder := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "intruder", Namespace: f.ns},
				Spec: appTemplate("intruder", "250m").Spec}
			Expect(k8sClient.Create(ctx, intruder)).To(Succeed())
			r := f.call(f.h, flagger.StagePromotion)
			expectStatus(r, http.StatusForbidden, capacityv1alpha1.ReasonPromotionHeld)
			e := entryOf(rr)
			Expect(e).NotTo(BeNil())
			Expect(e.State).To(Equal(capacityv1alpha1.ReservationActive), "holding never releases the reservation")
			Expect(cond(f.get(rr), capacityv1alpha1.ConditionCapacityConflict).Status).To(Equal(metav1.ConditionTrue))

			By("the unmanaged pod goes away: the promotion is confirmed")
			f.deletePods([]*corev1.Pod{intruder}, "compute")
			expectStatus(f.call(f.h, flagger.StagePromotion), http.StatusOK, "approved")
		})

		It("AT10, T25: duplicate and concurrent gate calls from two operator replicas converge on one request and one reservation", func() {
			f, _, _ := flaggerApp("2", nil)
			handlers := []*flagger.Handler{f.handler(freshClient()), f.handler(freshClient())}
			var wg sync.WaitGroup
			answers := make([]flagger.Response, 12)
			for i := range answers {
				wg.Go(func() {
					defer GinkgoRecover()
					answers[i] = f.call(handlers[i%2], flagger.StageRollout)
				})
			}
			wg.Wait()
			for _, a := range answers {
				Expect(a.Status).To(Equal(http.StatusOK), a.Text)
			}
			rr := f.only()
			Expect(f.ledger()).To(HaveLen(1))
			Expect(entryOf(rr)).NotTo(BeNil())
		})

		It("crash recovery: a lost answer, or a crash after creating the request, is answered again without a duplicate", func() {
			f, _, _ := flaggerApp("2", nil)
			By("the operator crashes after creating the request, before deciding")
			canary, err := flagger.GetCanary(ctx, f.c, f.ns, "app")
			Expect(err).NotTo(HaveOccurred())
			_, err = f.h.EnsureRelease(ctx, canary, "x", flagger.StageRollout)
			Expect(err).NotTo(HaveOccurred())
			Expect(f.ledger()).To(BeEmpty())

			By("Flagger retries against a restarted operator; the answer is lost (crash after the ledger write)")
			_ = f.call(f.handler(freshClient()), flagger.StageRollout)
			Expect(f.ledger()).To(HaveLen(1))

			By("the next retry is answered from the ledger")
			expectStatus(f.call(f.handler(freshClient()), flagger.StageRollout), http.StatusOK, "approved")
			f.only()
			Expect(f.ledger()).To(HaveLen(1))
		})

		It("authorization boundary: a request squatting on the gate's name is refused; an expired approval gets a new request", func() {
			f, _, _ := flaggerApp("2", func(s *capacityv1alpha1.CapacityPolicySpec) {
				s.ApprovalTTL = &metav1Duration{Duration: time.Minute}
			})
			canary, err := flagger.GetCanary(ctx, f.c, f.ns, "app")
			Expect(err).NotTo(HaveOccurred())
			made, err := f.h.EnsureRelease(ctx, canary, "", flagger.StageRollout)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, made)).To(Succeed())
			Eventually(func() []capacityv1alpha1.ReleaseRequest { return f.requests() }).Should(BeEmpty())
			squat := made.DeepCopy()
			squat.ObjectMeta = metav1.ObjectMeta{Name: made.Name, Namespace: f.ns}
			squat.Spec.Replicas = new(int32(1)) // understates Green
			Expect(k8sClient.Create(ctx, squat)).To(Succeed())
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "does not match")
			Expect(f.ledger()).To(BeEmpty())
			Expect(k8sClient.Delete(ctx, squat)).To(Succeed())
			Eventually(func() []capacityv1alpha1.ReleaseRequest { return f.requests() }).Should(BeEmpty())

			By("an approval that Flagger never used expires; the next call opens a new request")
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			first := f.only()
			f.clk.Step(2 * time.Minute)
			Expect(f.settle(first).Status.Phase).To(Equal(capacityv1alpha1.PhaseExpired))
			expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
			rrs := f.requests()
			Expect(rrs).To(HaveLen(2))
			names := []string{rrs[0].Name, rrs[1].Name}
			Expect(names).To(ContainElement(HaveSuffix("-r2")))
		})

		Context("storage preflight", func() {
			rwo := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
			rwx := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}

			It("S02, S13: capacity fits but Blue and Green would write the same RWO volume, so the gate holds with Green at zero", func() {
				f := newFlaggerFixture(nil)
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				claimCSI(f.ns, "data", rwo, "vol-s02")
				green := f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("data", false))
				f.setTemplate("app-primary", mountClaim("data", false))
				var primary appsv1.Deployment
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: "app-primary"}, &primary)).To(Succeed())
				f.runPods(&primary, 2)
				f.canary()

				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "SharedWritableVolume")
				rr := f.only()
				Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
				Expect(rr.Status.Decision).To(Equal(capacityv1alpha1.DecisionUnsafe))
				Expect(cond(rr, capacityv1alpha1.ConditionCapacityAvailable).Status).To(Equal(metav1.ConditionTrue), "S13: capacity fits")
				Expect(cond(rr, capacityv1alpha1.ConditionStorageSafe).Status).To(Equal(metav1.ConditionFalse))
				Expect(rr.Status.Storage.Conflicts).NotTo(BeEmpty())
				Expect(rr.Status.Storage.Conflicts[0].Users).To(ContainElement(ContainSubstring("Deployment/app-primary")))
				Expect(rr.Status.Storage.Volumes[0].Identity).To(HavePrefix("csi/disk.csi.example/"))
				Expect(rr.Status.Storage.Volumes[0].Identity).NotTo(ContainSubstring("vol-s02"), "handles are never exposed")
				Expect(entryOf(rr)).To(BeNil())
				var g appsv1.Deployment
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(green), &g)).To(Succeed())
				Expect(*g.Spec.Replicas).To(Equal(int32(0)))
				Expect(f.events.has(capacityv1alpha1.ReasonStorageConflict)).To(BeTrue())
			})

			It("S12: audit mode reports the storage conflict and lets the rollout through without a reservation", func() {
				f := newFlaggerFixture(func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = capacityv1alpha1.ModeAudit })
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				claimCSI(f.ns, "data", rwo, "vol-s12")
				f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("data", false))
				f.setTemplate("app-primary", mountClaim("data", false))
				f.canary()
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "audit")
				rr := f.only()
				Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
				Expect(cond(rr, capacityv1alpha1.ConditionStorageSafe).Status).To(Equal(metav1.ConditionFalse))
				Expect(f.events.has("StorageRisk")).To(BeTrue())
				Expect(f.ledger()).To(BeEmpty())
			})

			It("S08, S06: a StatefulSet pod's claim, and another namespace's claim on the same CSI volume, are both found", func() {
				f := newFlaggerFixture(nil)
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				claimCSI(f.ns, "data-db-0", rwo, "vol-s08")
				sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: f.ns},
					Spec: appsv1.StatefulSetSpec{ServiceName: "db", Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}},
						Template: appTemplate("db", "10m")}}
				Expect(k8sClient.Create(ctx, sts)).To(Succeed())
				podUsing(f.ns, "db-0", "data-db-0", ownerRef("StatefulSet", "db", sts.UID))
				f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("data-db-0", true))
				f.canary()
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "SharedWritableVolume")
				rr := f.only()
				Expect(rr.Status.Storage.Conflicts[0].Users).To(ContainElement(ContainSubstring("StatefulSet/db")))

				By("S06: Green's own claim, but its volume is the same CSI volume as a claim in another namespace")
				other := "other-" + f.ns
				Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: other}})).To(Succeed())
				claimCSI(other, "shared", rwo, "vol-s06")
				podUsing(other, "writer", "shared", nil)
				claimCSI(f.ns, "mine", rwo, "vol-s06")
				f.setTemplate("app", mountClaim("mine", false))
				rr = f.settle(rr) // the old request is superseded by the new template
				Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseSuperseded))
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "SharedWritableVolume")
				var c *capacityv1alpha1.ReleaseRequest
				for _, x := range f.requests() {
					if x.UID != rr.UID {
						c = &x
					}
				}
				Expect(c.Status.Storage.Conflicts[0].Users).To(ContainElement(ContainSubstring("Pod/" + other + "/writer")))
			})

			It("S09: a claim that does not exist makes storage Unknown, and enforce mode holds", func() {
				f := newFlaggerFixture(nil)
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("missing", false))
				f.canary()
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "UnknownStorageIdentity")
				Expect(f.only().Status.Decision).To(Equal(capacityv1alpha1.DecisionUnknown))
			})

			It("S10: a new writer of shared storage revokes an unclaimed approval, but only holds the promotion of a running rollout", func() {
				f := newFlaggerFixture(nil)
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				claimCSI(f.ns, "assets", rwx, "vol-s10")
				green := f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("assets", true))
				f.setTemplate("app-primary", mountClaim("assets", true))
				f.canary()
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved") // S07: read-only RWX sharing
				rr := f.only()
				digest := entryOf(rr).Evidence.StorageDigest
				Expect(digest).To(HavePrefix("sha256:"))
				Expect(entryOf(rr).Evidence.StorageDecision).To(Equal(capacityv1alpha1.StorageSafe))

				By("an unmanaged writer appears before the rollout starts: the approval is revoked")
				w := podUsing(f.ns, "writer", "assets", nil)
				rr = f.settle(rr)
				Expect(rr.Status.Phase).To(Equal(capacityv1alpha1.PhaseQueued))
				Expect(rr.Status.ReasonCode).To(Equal("SharedWritableVolume"))
				Expect(f.events.has(capacityv1alpha1.ReasonApprovalRevoked)).To(BeTrue())
				Expect(entryOf(rr)).To(BeNil())

				By("the writer leaves; the rollout is approved again and starts")
				f.deletePods([]*corev1.Pod{w}, "")
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusOK, "approved")
				f.setCanary(flagger.PhaseProgressing, f.clk.Now().Add(time.Second))
				f.settleDeployment(green, 2)
				f.runPods(green, 2)
				rr = f.settle(rr)
				Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationActive))

				By("a writer appears during the rollout: the reservation is kept, the promotion is held")
				podUsing(f.ns, "writer-2", "assets", nil)
				r := f.call(f.h, flagger.StagePromotion)
				expectStatus(r, http.StatusForbidden, capacityv1alpha1.ReasonPromotionHeld)
				Expect(r.Text).To(ContainSubstring("shared writable storage is blocked"))
				rr = f.get(rr)
				Expect(entryOf(rr).State).To(Equal(capacityv1alpha1.ReservationActive))
				Expect(cond(rr, capacityv1alpha1.ConditionStorageSafe).Status).To(Equal(metav1.ConditionFalse))
			})

			It("S11: a terminating pod still writing the volume blocks read-only sharing until it is gone", func() {
				f := newFlaggerFixture(nil)
				f.quota("compute", rlist("requests.cpu", "8", "pods", "20"), rlist("requests.cpu", "0", "pods", "0"))
				claimCSI(f.ns, "data", rwx, "vol-s11")
				f.blueGreen("app", "250m")
				f.setTemplate("app", mountClaim("data", true))
				old := podUsing(f.ns, "old-0", "data", nil)
				old.Finalizers = []string{"capacityops.test/hold"}
				Expect(k8sClient.Update(ctx, old)).To(Succeed())
				Expect(k8sClient.Delete(ctx, old)).To(Succeed())
				f.canary()
				expectStatus(f.call(f.h, flagger.StageRollout), http.StatusForbidden, "SharedWritableVolume")
				rr := f.only()
				Expect(rr.Status.Storage.Conflicts[0].Users).To(ContainElement(ContainSubstring("terminating")))

				By("the terminating pod is gone: read-only sharing of RWX storage is allowed (S07)")
				Eventually(func() error {
					var p corev1.Pod
					if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(old), &p); err != nil {
						return client.IgnoreNotFound(err)
					}
					p.Finalizers = nil
					return k8sClient.Update(ctx, &p)
				}).Should(Succeed())
				Eventually(func() string {
					return f.call(f.h, flagger.StageRollout).Text
				}).Should(ContainSubstring("approved"))
				Expect(strings.Contains(f.get(rr).Status.Storage.Message, "access is compatible")).To(BeTrue())
			})
		})
	})
})
