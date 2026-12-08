/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

var _ = Describe("config/samples", func() {
	It("are accepted by the generated CRD schemas", func() {
		files, err := filepath.Glob(filepath.Join("..", "..", "config", "samples", "capacity_*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).NotTo(BeEmpty())
		for _, f := range files {
			data, err := os.ReadFile(f)
			Expect(err).NotTo(HaveOccurred())
			obj := &unstructured.Unstructured{}
			Expect(yaml.Unmarshal(data, &obj.Object)).To(Succeed(), f)
			Expect(k8sClient.Create(ctx, obj)).To(Succeed(), f)
			Expect(k8sClient.Delete(ctx, obj)).To(Succeed(), f)
		}
	})
})
