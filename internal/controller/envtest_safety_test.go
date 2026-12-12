/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
)

var _ = Describe("envtest isolation", func() {
	It("runs against its own throw-away control plane, never an existing cluster", func() {
		Expect(testEnv.UseExistingCluster).NotTo(BeNil())
		Expect(*testEnv.UseExistingCluster).To(BeFalse())
		// envtest starts kube-apiserver and etcd only: a real cluster always has nodes.
		nodes := &corev1.NodeList{}
		Expect(k8sClient.List(ctx, nodes)).To(Succeed())
		Expect(nodes.Items).To(BeEmpty())
		Expect(cfg.Host).To(MatchRegexp(`^(https?://)?127\.0\.0\.1:\d+`))
	})

	It("refuses USE_EXISTING_CLUSTER=true", func() {
		env := func(v string) func(string) string {
			return func(k string) string {
				if k == "USE_EXISTING_CLUSTER" {
					return v
				}
				return ""
			}
		}
		Expect(refuseExistingCluster(env("true"))).NotTo(Succeed())
		Expect(refuseExistingCluster(env("TRUE"))).NotTo(Succeed())
		Expect(refuseExistingCluster(env("1"))).NotTo(Succeed())
		Expect(refuseExistingCluster(env(""))).To(Succeed())
		Expect(refuseExistingCluster(env("false"))).To(Succeed())
	})
})
