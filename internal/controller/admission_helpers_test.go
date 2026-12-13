/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Phase E fixtures. The admission policies and the operator's RBAC are
// rendered from the Helm chart itself (charts/capacityops) with the pinned
// helm binary, so the CEL that is tested is the CEL that ships. The operator
// runs as its ServiceAccount (impersonated), with exactly the chart's RBAC.

const (
	opNamespace = "capacityops-system"
	opSA        = "capacityops"
	opUser      = "system:serviceaccount:" + opNamespace + ":" + opSA
	chartLabel  = "app.kubernetes.io/instance=capacityops"
)

// helmBinary is the pinned helm (make helm); HELM overrides it.
func helmBinary() string {
	if h := os.Getenv("HELM"); h != "" {
		return h
	}
	return filepath.Join("..", "..", "bin", "helm")
}

// renderChart renders templates of the chart with the operator's identity.
func renderChart(templates []string, sets ...string) []*unstructured.Unstructured {
	GinkgoHelper()
	args := make([]string, 0, 7+2*len(templates)+2*len(sets))
	args = append(args, "template", "capacityops", filepath.Join("..", "..", "charts", "capacityops"),
		"--namespace", opNamespace, "--set", "serviceAccount.name="+opSA)
	for _, t := range templates {
		args = append(args, "--show-only", t)
	}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command(helmBinary(), args...).CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), "helm template (run `make helm`): %s", out)
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	var objs []*unstructured.Unstructured
	for {
		u := &unstructured.Unstructured{}
		err := dec.Decode(&u.Object)
		if errors.Is(err, io.EOF) {
			break
		}
		Expect(err).NotTo(HaveOccurred())
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
	return objs
}

// installChartAdmission installs the chart's admission policies and the
// operator RBAC, and removes them when the container ends. It waits until
// the status-integrity policy is in force (a non-operator status write is
// refused), and on cleanup until it no longer is.
func installChartAdmission(sets ...string) {
	GinkgoHelper()
	err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: opNamespace}})
	if !apierrors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
	objs := renderChart([]string{"templates/rbac.yaml", "templates/admission.yaml"}, sets...)
	Expect(objs).NotTo(BeEmpty())
	for _, o := range objs {
		Expect(k8sClient.Create(ctx, o)).To(Succeed(), "%s %s", o.GetKind(), o.GetName())
	}
	sentinel := &capacityv1alpha1.CapacityPolicy{ObjectMeta: metav1.ObjectMeta{GenerateName: "sentinel-"},
		Spec: capacityv1alpha1.CapacityPolicySpec{NamespaceSelector: metav1.LabelSelector{
			MatchLabels: map[string]string{"capacityops.io/none": "none"}}}}
	Expect(k8sClient.Create(ctx, sentinel)).To(Succeed())
	statusGuarded := func() bool {
		var p capacityv1alpha1.CapacityPolicy
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sentinel), &p)).To(Succeed())
		p.Status.MatchedNamespaces++
		err := k8sClient.Status().Update(ctx, &p, client.DryRunAll)
		return err != nil && apierrors.IsForbidden(err)
	}
	if hasKind(objs, "ValidatingAdmissionPolicy", "capacityops-status-integrity") {
		Eventually(statusGuarded).WithTimeout(30 * time.Second).Should(BeTrue())
	}
	DeferCleanup(func() {
		for _, o := range slices.Backward(objs) {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, o))).To(Succeed())
		}
		Eventually(statusGuarded).WithTimeout(30 * time.Second).Should(BeFalse())
		Expect(k8sClient.Delete(ctx, sentinel)).To(Succeed())
	})
}

func hasKind(objs []*unstructured.Unstructured, kind, name string) bool {
	for _, o := range objs {
		if o.GetKind() == kind && o.GetName() == name {
			return true
		}
	}
	return false
}

// impersonating returns a client acting as user with groups.
func impersonating(user string, groups ...string) client.Client {
	GinkgoHelper()
	c := rest.CopyConfig(cfg)
	c.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: append(groups, "system:authenticated")}
	cl, err := client.New(c, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	return cl
}

// operatorClient acts as the operator's ServiceAccount.
func operatorClient() client.Client {
	return impersonating(opUser, "system:serviceaccounts", "system:serviceaccounts:"+opNamespace)
}

// asOperator switches a fixture's controllers and gate to the operator
// identity, with the revision-lock confirmation the chart enables. f.c stays
// an administrator: it plays Flagger (Canary status).
func asOperator(f *flaggerFixture) client.Client {
	op := operatorClient()
	f.r = f.reconciler(op)
	f.sweep = &CapacityPolicyReconciler{Client: op, APIReader: op, Clock: f.clk, Recorder: f.events,
		Store: &reservation.Store{Reader: op, Writer: op}, Backoff: testBackoff}
	f.h = flagger.NewHandler(op, op, f.r, logr.Discard(), 8)
	f.h.Lock = &flagger.LockProber{Writer: op, Attempts: 50, Interval: 20 * time.Millisecond}
	return op
}
