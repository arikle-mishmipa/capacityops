/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

var _ = Describe("CRD schema validation", func() {
	It("applies CapacityPolicy defaults (audit mode, 1 concurrent rollout, TTLs)", func() {
		p := &capacityv1alpha1.CapacityPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "defaults"},
			Spec:       capacityv1alpha1.CapacityPolicySpec{},
		}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, p)).To(Succeed()) })
		Expect(p.Spec.Mode).To(Equal(capacityv1alpha1.ModeAudit))
		Expect(p.Spec.MaxConcurrentRollouts).To(Equal(int32(1)))
		Expect(p.Spec.ApprovalTTL.Duration.String()).To(Equal("10m0s"))
		Expect(p.Spec.QueueTimeout.Duration.String()).To(Equal("1h0m0s"))
		Expect(p.Spec.HPAHeadroom.Mode).To(Equal(capacityv1alpha1.HPAHeadroomMaxReplicas))
	})

	It("rejects an invalid enforcement mode", func() {
		p := &capacityv1alpha1.CapacityPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "badmode"},
			Spec:       capacityv1alpha1.CapacityPolicySpec{Mode: "block"},
		}
		Expect(k8sClient.Create(ctx, p)).NotTo(Succeed())
	})

	It("rejects a ReleaseRequest without target or revision", func() {
		rr := &capacityv1alpha1.ReleaseRequest{
			ObjectMeta: metav1.ObjectMeta{Name: "empty", Namespace: "default"},
		}
		Expect(k8sClient.Create(ctx, rr)).NotTo(Succeed())
	})

	It("defaults ReleaseRequest strategy/source and keeps revision immutable", func() {
		rr := &capacityv1alpha1.ReleaseRequest{
			ObjectMeta: metav1.ObjectMeta{Name: "immutable", Namespace: "default"},
			Spec: capacityv1alpha1.ReleaseRequestSpec{
				Target:   capacityv1alpha1.WorkloadReference{Name: "podinfo"},
				Revision: "abc",
			},
		}
		Expect(k8sClient.Create(ctx, rr)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, rr)).To(Succeed()) })
		Expect(rr.Spec.Strategy).To(Equal(capacityv1alpha1.StrategyBlueGreen))
		Expect(rr.Spec.Source).To(Equal(capacityv1alpha1.SourceManual))
		Expect(rr.Spec.Target.Kind).To(Equal("Deployment"))

		rr.Spec.Revision = "def"
		Expect(k8sClient.Update(ctx, rr)).NotTo(Succeed())
	})
})

var _ = Describe("CapacityPolicy nested defaults", func() {
	It("defaults all validation toggles to true", func() {
		p := &capacityv1alpha1.CapacityPolicy{ObjectMeta: metav1.ObjectMeta{Name: "nested"}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, p)).To(Succeed()) })
		Expect(*p.Spec.Resources.CPU).To(BeTrue())
		Expect(*p.Spec.Resources.Memory).To(BeTrue())
		Expect(*p.Spec.Resources.Pods).To(BeTrue())
		Expect(*p.Spec.Resources.Limits).To(BeTrue())
		Expect(*p.Spec.Surge.Enabled).To(BeTrue())
	})
})
