/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

func int32p(v int32) *int32 { return new(v) }

var policySeq int

// newPolicy returns a CapacityPolicy with a unique name.
func newPolicy(mutate func(*capacityv1alpha1.CapacityPolicySpec)) *capacityv1alpha1.CapacityPolicy {
	policySeq++
	p := &capacityv1alpha1.CapacityPolicy{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("policy-%d", policySeq)}}
	if mutate != nil {
		mutate(&p.Spec)
	}
	return p
}

var _ = Describe("CapacityPolicy schema", func() {
	It("applies defaults: audit, NextScaleUp, promotion reserved, all dimensions, TTLs", func() {
		p := newPolicy(nil)
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, p)).To(Succeed()) })
		Expect(p.Spec.Mode).To(Equal(capacityv1alpha1.ModeAudit))
		Expect(p.Spec.MaxConcurrentRollouts).To(Equal(int32(1)))
		Expect(p.Spec.ApprovalTTL.Duration).To(Equal(10 * time.Minute))
		Expect(p.Spec.QueueTimeout.Duration).To(Equal(time.Hour))
		Expect(p.Spec.HPAProtection.Mode).To(Equal(capacityv1alpha1.ProtectionNextScaleUp))
		Expect(*p.Spec.Promotion.Reserve).To(BeTrue())
		for _, b := range []*bool{p.Spec.Resources.CPU, p.Spec.Resources.Memory, p.Spec.Resources.EphemeralStorage,
			p.Spec.Resources.Pods, p.Spec.Resources.Limits} {
			Expect(b).NotTo(BeNil())
			Expect(*b).To(BeTrue())
		}
	})

	DescribeTable("accepts valid protection policies",
		func(h capacityv1alpha1.HPAProtectionPolicy) {
			p := newPolicy(func(s *capacityv1alpha1.CapacityPolicySpec) { s.HPAProtection = h })
			Expect(k8sClient.Create(ctx, p)).To(Succeed())
			Expect(k8sClient.Delete(ctx, p)).To(Succeed())
		},
		Entry("None", capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionNone}),
		Entry("NextScaleUp", capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionNextScaleUp}),
		Entry("MaxReplicas", capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionMaxReplicas}),
		Entry("FixedReplicas with replicas", capacityv1alpha1.HPAProtectionPolicy{
			Mode: capacityv1alpha1.ProtectionFixedReplicas, Replicas: int32p(2)}),
		Entry("Percentage with percentage", capacityv1alpha1.HPAProtectionPolicy{
			Mode: capacityv1alpha1.ProtectionPercentage, Percentage: int32p(50)}),
	)

	DescribeTable("rejects invalid policies",
		func(mutate func(*capacityv1alpha1.CapacityPolicySpec), msg string) {
			p := newPolicy(mutate)
			err := k8sClient.Create(ctx, p)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(msg))
		},
		Entry("unknown enforcement mode", func(s *capacityv1alpha1.CapacityPolicySpec) { s.Mode = "block" }, "mode"),
		Entry("unknown protection mode", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection.Mode = "Everything"
		}, "hpaProtection.mode"),
		Entry("FixedReplicas without replicas", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection.Mode = capacityv1alpha1.ProtectionFixedReplicas
		}, "replicas is required when mode is FixedReplicas"),
		Entry("replicas with another mode", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionNextScaleUp, Replicas: int32p(2)}
		}, "replicas is only allowed when mode is FixedReplicas"),
		Entry("Percentage without percentage", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection.Mode = capacityv1alpha1.ProtectionPercentage
		}, "percentage is required when mode is Percentage"),
		Entry("percentage with another mode", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionMaxReplicas, Percentage: int32p(10)}
		}, "percentage is only allowed when mode is Percentage"),
		Entry("zero percentage", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionPercentage, Percentage: int32p(0)}
		}, "percentage"),
		Entry("zero fixed replicas", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.HPAProtection = capacityv1alpha1.HPAProtectionPolicy{Mode: capacityv1alpha1.ProtectionFixedReplicas, Replicas: int32p(0)}
		}, "replicas"),
		Entry("zero concurrent rollouts", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.MaxConcurrentRollouts = -1
		}, "maxConcurrentRollouts"),
		Entry("approvalTTL of zero", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.ApprovalTTL = &metav1.Duration{}
		}, "approvalTTL must be between 1s and 24h"),
		Entry("approvalTTL above 24h", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.ApprovalTTL = &metav1.Duration{Duration: 48 * time.Hour}
		}, "approvalTTL must be between 1s and 24h"),
		Entry("negative queueTimeout", func(s *capacityv1alpha1.CapacityPolicySpec) {
			s.QueueTimeout = &metav1.Duration{Duration: -time.Second}
		}, "queueTimeout must be at least 1s"),
	)
})

var rrSeq int

func newRelease(mutate func(*capacityv1alpha1.ReleaseRequestSpec)) *capacityv1alpha1.ReleaseRequest {
	rrSeq++
	rr := &capacityv1alpha1.ReleaseRequest{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("rr-%d", rrSeq), Namespace: "default"},
		Spec: capacityv1alpha1.ReleaseRequestSpec{
			Target:   capacityv1alpha1.WorkloadReference{Name: "podinfo"},
			Baseline: &capacityv1alpha1.WorkloadReference{Name: "podinfo-primary"},
			Revision: "6.7.1",
			Replicas: int32p(2),
		},
	}
	if mutate != nil {
		mutate(&rr.Spec)
	}
	return rr
}

const validIdentity = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var _ = Describe("ReleaseRequest schema", func() {
	It("rejects a ReleaseRequest without a target", func() {
		rr := &capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: "empty", Namespace: "default"}}
		Expect(k8sClient.Create(ctx, rr)).NotTo(Succeed())
	})

	It("defaults strategy, source and kind; revision is optional", func() {
		rr := newRelease(func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Revision = "" })
		Expect(k8sClient.Create(ctx, rr)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, rr)).To(Succeed()) })
		Expect(rr.Spec.Strategy).To(Equal(capacityv1alpha1.StrategyBlueGreen))
		Expect(rr.Spec.Source).To(Equal(capacityv1alpha1.SourceManual))
		Expect(rr.Spec.Target.Kind).To(Equal("Deployment"))
	})

	DescribeTable("rejects invalid release specs",
		func(mutate func(*capacityv1alpha1.ReleaseRequestSpec), msg string) {
			err := k8sClient.Create(ctx, newRelease(mutate))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(msg))
		},
		Entry("zero replicas", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Replicas = int32p(0) }, "replicas"),
		Entry("malformed expected identity", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.ExpectedIdentity = "sha256:XYZ"
		}, "expectedIdentity"),
		Entry("Flagger source without Flagger reference", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Source = capacityv1alpha1.SourceFlagger
		}, "flagger is required when source is Flagger"),
		Entry("empty canary name", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Source = capacityv1alpha1.SourceFlagger
			s.Flagger = &capacityv1alpha1.FlaggerReference{}
		}, "canaryName"),
		Entry("unsupported workload kind", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Target.Kind = "StatefulSet"
		}, "kind"),
	)

	DescribeTable("keeps the whole spec immutable after creation",
		func(mutate func(*capacityv1alpha1.ReleaseRequestSpec), msg string) {
			rr := newRelease(func(s *capacityv1alpha1.ReleaseRequestSpec) {
				s.ExpectedIdentity = validIdentity
				s.Source = capacityv1alpha1.SourceFlagger
				s.Flagger = &capacityv1alpha1.FlaggerReference{CanaryName: "podinfo", Checksum: "abc"}
			})
			Expect(k8sClient.Create(ctx, rr)).To(Succeed())
			DeferCleanup(func() { Expect(k8sClient.Delete(ctx, rr)).To(Succeed()) })
			mutate(&rr.Spec)
			err := k8sClient.Update(ctx, rr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(msg))
		},
		Entry("target name", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Target.Name = "other" }, "target is immutable"),
		Entry("target UID", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Target.UID = "1234" }, "target is immutable"),
		Entry("baseline changed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Baseline.Name = "x" }, "baseline is immutable"),
		Entry("baseline removed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Baseline = nil }, "baseline is immutable"),
		Entry("revision changed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Revision = "6.7.2" }, "revision is immutable"),
		Entry("revision removed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Revision = "" }, "revision is immutable"),
		Entry("expected identity changed", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.ExpectedIdentity = "sha256:" + fmt.Sprintf("%064d", 1)
		}, "expectedIdentity is immutable"),
		Entry("strategy changed", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Strategy = capacityv1alpha1.StrategyRollingUpdate
		}, "strategy is immutable"),
		Entry("replicas changed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Replicas = int32p(5) }, "replicas is immutable"),
		Entry("replicas removed", func(s *capacityv1alpha1.ReleaseRequestSpec) { s.Replicas = nil }, "replicas is immutable"),
		Entry("source changed", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Source = capacityv1alpha1.SourceManual
			s.Flagger = nil
		}, "source is immutable"),
		Entry("flagger checksum changed", func(s *capacityv1alpha1.ReleaseRequestSpec) {
			s.Flagger.Checksum = "def"
		}, "flagger is immutable"),
	)

	It("allows cancel to be set once and never reverted", func() {
		rr := newRelease(nil)
		Expect(k8sClient.Create(ctx, rr)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, rr)).To(Succeed()) })
		rr.Spec.Cancel = true
		Expect(k8sClient.Update(ctx, rr)).To(Succeed())
		rr.Spec.Cancel = false
		err := k8sClient.Update(ctx, rr)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cancel cannot be reverted"))
	})

	It("allows status updates without touching the immutable spec", func() {
		rr := newRelease(nil)
		Expect(k8sClient.Create(ctx, rr)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, rr)).To(Succeed()) })
		rr.Status.Phase = capacityv1alpha1.PhaseQueued
		rr.Status.Decision = capacityv1alpha1.DecisionInsufficient
		rr.Status.ReasonCode = "InsufficientQuota"
		rr.Status.Identity = &capacityv1alpha1.ReleaseIdentity{Revision: validIdentity, DemandDigest: validIdentity}
		rr.Status.LimitingConstraint = &capacityv1alpha1.ConstraintReference{
			Domain: "ResourceQuota/default/compute", Resource: "requests.cpu"}
		Expect(k8sClient.Status().Update(ctx, rr)).To(Succeed())
	})
})
