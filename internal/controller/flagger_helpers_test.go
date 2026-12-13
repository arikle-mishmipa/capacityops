/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
)

// Test fixtures for Phase D. envtest has no Flagger: the tests write the
// Canary status and create ReplicaSets and pods the way Flagger and the
// Deployment controller would. The gate handler, the release controller and
// the ledger run for real against envtest's kube-apiserver.

// canaryCRDPath is the vendored Flagger v1.45.0 Canary CRD.
var canaryCRDPath = filepath.Join("..", "integrations", "flagger", "testdata", "canaries.flagger.app.yaml")

// installCanaryCRD installs the Canary CRD for the rest of the ordered
// container; clients created afterwards (freshClient) know it.
func installCanaryCRD() {
	// A previous container may still be deleting it.
	Eventually(func() bool {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("apiextensions.k8s.io/v1")
		u.SetKind("CustomResourceDefinition")
		err := k8sClient.Get(ctx, client.ObjectKey{Name: "canaries.flagger.app"}, u)
		return apierrors.IsNotFound(err) || (err == nil && u.GetDeletionTimestamp() == nil)
	}).WithTimeout(60 * time.Second).Should(BeTrue())
	crds, err := envtest.InstallCRDs(cfg, envtest.CRDInstallOptions{Paths: []string{canaryCRDPath}, ErrorIfPathMissing: true})
	Expect(err).NotTo(HaveOccurred())
	Expect(crds).To(HaveLen(1))
	DeferCleanup(func() {
		Expect(envtest.UninstallCRDs(cfg, envtest.CRDInstallOptions{Paths: []string{canaryCRDPath}})).To(Succeed())
	})
}

// waitCanaryCRDGone waits until the Canary CRD is fully removed and the
// discovery cache no longer serves it.
func waitCanaryCRDGone() {
	GinkgoHelper()
	Eventually(func() bool {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("apiextensions.k8s.io/v1")
		u.SetKind("CustomResourceDefinition")
		return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKey{Name: "canaries.flagger.app"}, u))
	}).WithTimeout(60 * time.Second).Should(BeTrue())
	Eventually(func() bool {
		_, err := flagger.GetCanary(ctx, freshClient(), "default", "probe")
		return errors.Is(err, flagger.ErrNotInstalled)
	}).WithTimeout(60 * time.Second).Should(BeTrue())
}

// freshClient models a separate operator process (own REST mapper and connection).
func freshClient() client.Client {
	c, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	return c
}

type flaggerFixture struct {
	*fixture
	c client.Client
	h *flagger.Handler
}

// newFlaggerFixture is a fixture whose controller and gate use a fresh client.
func newFlaggerFixture(mutate func(*capacityv1alpha1.CapacityPolicySpec)) *flaggerFixture {
	f := newFixture(mutate)
	c := freshClient()
	f.r = f.reconciler(c)
	return &flaggerFixture{fixture: f, c: c, h: flagger.NewHandler(c, c, f.r, logr.Discard(), 8)}
}

// handler returns another gate instance (another operator process) on client c.
func (f *flaggerFixture) handler(c client.Client) *flagger.Handler {
	return flagger.NewHandler(c, c, f.reconciler(c), logr.Discard(), 8)
}

// canaryName is every test's Canary; it targets the Deployment "app".
const canaryName = "app"

// canary creates the Flagger Canary for Deployment "app", Blue/Green on the
// plain Kubernetes provider, in phase Succeeded from an earlier release.
func (f *flaggerFixture) canary() {
	name, target := canaryName, "app"
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(flagger.CanaryGVK)
	u.SetNamespace(f.ns)
	u.SetName(name)
	u.Object["spec"] = map[string]any{
		"provider":  "kubernetes",
		"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": target},
		"service":   map[string]any{"port": int64(9898)},
		"analysis": map[string]any{"interval": "10s", "threshold": int64(2), "iterations": int64(2),
			"webhooks": gateHooks()},
	}
	Expect(f.c.Create(ctx, u)).To(Succeed())
	f.setCanary(flagger.PhaseSucceeded, f.clk.Now().Add(-time.Hour))
}

// gateHooks are the CapacityOps gate webhooks as a Canary declares them
// (the chart's require-gate policy checks them in enforce namespaces).
func gateHooks() []any {
	const gate = "http://capacityops-gate.capacityops-system/gate/"
	return []any{
		map[string]any{"name": "capacity-gate", "type": "confirm-rollout", "url": gate + "confirm-rollout"},
		map[string]any{"name": "capacity-promotion", "type": "confirm-promotion", "url": gate + "confirm-promotion"},
		map[string]any{"name": "capacity-abort", "type": "rollback", "url": gate + "rollback"},
	}
}

// setCanary writes the Canary status as Flagger would.
func (f *flaggerFixture) setCanary(phase string, at time.Time) {
	f.setCanarySpecs(phase, at, "", "")
}

// setCanarySpecs also sets Flagger's last applied and last promoted spec hashes.
func (f *flaggerFixture) setCanarySpecs(phase string, at time.Time, applied, promoted string) {
	Eventually(func() error {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(flagger.CanaryGVK)
		if err := f.c.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: canaryName}, u); err != nil {
			return err
		}
		st := map[string]any{"phase": phase, "lastTransitionTime": at.UTC().Format(time.RFC3339)}
		if applied != "" {
			st["lastAppliedSpec"] = applied
		}
		if promoted != "" {
			st["lastPromotedSpec"] = promoted
		}
		u.Object["status"] = st
		return f.c.Status().Update(ctx, u)
	}).Should(Succeed())
}

// call answers one gate call for the canary the way Flagger would make it.
func (f *flaggerFixture) call(h *flagger.Handler, stage flagger.Stage) flagger.Response {
	return h.Answer(ctx, stage, flagger.Payload{Name: canaryName, Namespace: f.ns, Phase: "Progressing", Checksum: "5d4c3b2a1"})
}

// requests lists the canary's ReleaseRequests.
func (f *flaggerFixture) requests() []capacityv1alpha1.ReleaseRequest {
	var list capacityv1alpha1.ReleaseRequestList
	Expect(k8sClient.List(ctx, &list, client.InNamespace(f.ns))).To(Succeed())
	var out []capacityv1alpha1.ReleaseRequest
	for _, rr := range list.Items {
		if rr.Spec.Flagger != nil && rr.Spec.Flagger.CanaryName == canaryName {
			out = append(out, rr)
		}
	}
	return out
}

// only returns the canary's single ReleaseRequest.
func (f *flaggerFixture) only() *capacityv1alpha1.ReleaseRequest {
	rrs := f.requests()
	Expect(rrs).To(HaveLen(1))
	return &rrs[0]
}

// setTemplate changes a Deployment's pod template (a new revision).
func (f *flaggerFixture) setTemplate(name string, mutate func(*corev1.PodTemplateSpec)) {
	Eventually(func() error {
		var d appsv1.Deployment
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: name}, &d); err != nil {
			return err
		}
		mutate(&d.Spec.Template)
		return k8sClient.Update(ctx, &d)
	}).Should(Succeed())
}

// promote copies Green's template (Deployment "app") to the primary as
// Flagger does, with a fresh flagger-id annotation (a new primary ReplicaSet
// every time).
func (f *flaggerFixture) promote() {
	const app = "app"
	var green appsv1.Deployment
	Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: f.ns, Name: app}, &green)).To(Succeed())
	f.setTemplate(app+"-primary", func(t *corev1.PodTemplateSpec) {
		t.Spec = *green.Spec.Template.Spec.DeepCopy()
		t.Annotations = map[string]string{"flagger-id": fmt.Sprintf("id-%d", time.Now().UnixNano())}
	})
}

// claimCSI creates a PersistentVolume with a CSI source and handle, and a
// claim in namespace ns bound to it (status written as the PV controller would).
func claimCSI(ns, name string, modes []corev1.PersistentVolumeAccessMode, handle string) {
	pvName := "pv-" + ns + "-" + name
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: modes, VolumeName: pvName, StorageClassName: new(""),
			Resources: corev1.VolumeResourceRequirements{Requests: rlist("storage", "1Gi")}}}
	Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: pvName},
		Spec: corev1.PersistentVolumeSpec{Capacity: rlist("storage", "1Gi"), AccessModes: modes, StorageClassName: "",
			ClaimRef: &corev1.ObjectReference{Namespace: ns, Name: name, UID: pvc.UID},
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
				Driver: "disk.csi.example", VolumeHandle: handle}}}}
	Expect(k8sClient.Create(ctx, pv)).To(Succeed())
	DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pv))).To(Succeed()) })
	pvc.Status = corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: modes,
		Capacity: rlist("storage", "1Gi")}
	Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
}

// mountClaim adds claim as volume "data" mounted at /data.
func mountClaim(claim string, readOnly bool) func(*corev1.PodTemplateSpec) {
	return func(t *corev1.PodTemplateSpec) {
		t.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}
		t.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "data", MountPath: "/data", ReadOnly: readOnly}}
	}
}

// podUsing creates a pod (owned by owner, if set) that mounts claim read-write.
func podUsing(ns, name, claim string, owner *metav1.OwnerReference) *corev1.Pod {
	t := appTemplate(name, "10m")
	mountClaim(claim, false)(&t)
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"app": name}},
		Spec: t.Spec}
	if owner != nil {
		p.OwnerReferences = []metav1.OwnerReference{*owner}
	}
	Expect(k8sClient.Create(ctx, p)).To(Succeed())
	return p
}

func ownerRef(kind, name string, uid types.UID) *metav1.OwnerReference {
	return &metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: name, UID: uid, Controller: new(true)}
}
