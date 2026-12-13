/*
Copyright 2026 arikle-mishmipa.
*/

package storage

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const ns = "team"

var (
	rwo  = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	rwop = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod}
	rwx  = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	rox  = []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany}
)

// claim returns a claim bound to a CSI volume with the given handle.
func claim(namespace, name string, modes []corev1.PersistentVolumeAccessMode, handle string) (corev1.PersistentVolumeClaim, corev1.PersistentVolume) {
	pvName := "pv-" + namespace + "-" + name
	c := corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + namespace + "-" + name)},
		Spec:   corev1.PersistentVolumeClaimSpec{AccessModes: modes, VolumeName: pvName, StorageClassName: new("csi")},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: modes}}
	pv := corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: pvName},
		Spec: corev1.PersistentVolumeSpec{AccessModes: modes,
			ClaimRef:               &corev1.ObjectReference{Namespace: namespace, Name: name, UID: c.UID},
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "disk.csi.example", VolumeHandle: handle}}}}
	return c, pv
}

func tmpl(volumes []corev1.Volume, mounts []corev1.VolumeMount) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: volumes,
		Containers: []corev1.Container{{Name: "app", Image: "app", VolumeMounts: mounts}}}}
}

// pvcVolume is volume "data" on claimName.
func pvcVolume(claimName string) corev1.Volume {
	return corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName}}}
}

func pod(namespace, name, owner, claimName string, readOnly bool) Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{pvcVolume(claimName)},
			Containers: []corev1.Container{{Name: "c", VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/d", ReadOnly: readOnly}}}}}}
	return Pod{Pod: p, Owner: owner}
}

// withData is a template mounting claim "data" at /data.
func withData(readOnly bool) corev1.PodTemplateSpec {
	return tmpl([]corev1.Volume{pvcVolume("data")}, []corev1.VolumeMount{{Name: "data", MountPath: "/data", ReadOnly: readOnly}})
}

func TestEvaluateScenarios(t *testing.T) {
	cRWO, pvRWO := claim(ns, "data", rwo, "h-1")
	cRWOP, pvRWOP := claim(ns, "data", rwop, "h-1")
	cRWX, pvRWX := claim(ns, "data", rwx, "h-1")
	cROX, pvROX := claim(ns, "data", rox, "h-1")
	cOther, pvOther := claim(ns, "other", rwo, "h-2")
	cAlias, pvAlias := claim(ns, "alias", rwo, "h-1")    // S06: different claim, same handle
	cRemote, pvRemote := claim("prod", "db", rwo, "h-1") // S06 across namespaces

	terminating := pod(ns, "old-0", "Deployment/app-primary", "data", false)
	terminating.Pod.DeletionTimestamp = new(metav1.Now())
	succeeded := pod(ns, "job-0", "Job/backup", "data", false)
	succeeded.Pod.Status.Phase = corev1.PodSucceeded
	candidatePod := pod(ns, "green-0", "Deployment/app", "data", false)
	candidatePod.Candidate = true

	cases := []struct {
		name     string
		in       Input
		decision Decision
		reason   Reason
		stage    Stage
	}{
		{name: "S01 stateless template", decision: NotApplicable, reason: ReasonNoPersistentStorage,
			in: Input{Template: tmpl([]corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
				[]corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}}), CandidateReplicas: 3, PromotionReplicas: 3}},
		{name: "S02 production and Green write the same RWO claim", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", false)}}},
		{name: "S03 RWOP claim needed twice", decision: Conflict, reason: ReasonExclusiveVolumeConflict, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWOP},
				Volumes: []corev1.PersistentVolume{pvRWOP}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", false)}}},
		{name: "S04 shared writable RWX", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 2, Claims: []corev1.PersistentVolumeClaim{cRWX},
				Volumes: []corev1.PersistentVolume{pvRWX}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", true)}}},
		{name: "S05 independent claims and volumes", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO, cOther},
				Volumes: []corev1.PersistentVolume{pvRWO, pvOther}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "other", false)}}},
		{name: "S06 different claim, same CSI volume handle", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO, cAlias},
				Volumes: []corev1.PersistentVolume{pvRWO, pvAlias}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "alias", false)}}},
		{name: "S06 same handle in another namespace", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO, cRemote},
				Volumes: []corev1.PersistentVolume{pvRWO, pvRemote}, Pods: []Pod{pod("prod", "db-0", "StatefulSet/db", "db", false)}}},
		{name: "S07 read-only sharing of RWX", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(true), CandidateReplicas: 2, PromotionReplicas: 2, Claims: []corev1.PersistentVolumeClaim{cRWX},
				Volumes: []corev1.PersistentVolume{pvRWX}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", true)}}},
		{name: "S07 read-only sharing of ROX", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(true), CandidateReplicas: 2, PromotionReplicas: 2, Claims: []corev1.PersistentVolumeClaim{cROX},
				Volumes: []corev1.PersistentVolume{pvROX}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", true)}}},
		{name: "S08 StatefulSet pod owns the claim", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{pod(ns, "db-0", "StatefulSet/db", "data", false)}}},
		{name: "S09 claim not found", decision: Unknown, reason: ReasonUnknownStorageIdentity,
			in: Input{Template: withData(false), CandidateReplicas: 1}},
		{name: "S09 bound volume not found", decision: Unknown, reason: ReasonUnknownStorageIdentity,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO}}},
		{name: "S11 terminating production pod still mounts the claim", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StageCandidate,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{terminating}}},
		{name: "finished pods do not use storage", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{succeeded}}},
		{name: "the release's own pods are the plan, not other users", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{candidatePod}}},
		{name: "S14 RWO read by two pods", decision: Conflict, reason: ReasonPotentialMultiAttachConflict, stage: StageCandidate,
			in: Input{Template: withData(true), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", true)}}},
		{name: "S14 RWOP read by two pods", decision: Conflict, reason: ReasonExclusiveVolumeConflict, stage: StageCandidate,
			in: Input{Template: withData(true), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWOP},
				Volumes: []corev1.PersistentVolume{pvRWOP}, Pods: []Pod{pod(ns, "app-primary-0", "Deployment/app-primary", "data", true)}}},
		{name: "a new RWO claim conflicts only at promotion", decision: Conflict, reason: ReasonSharedWritableVolume, stage: StagePromotion,
			in: Input{Template: withData(false), CandidateReplicas: 1, PromotionReplicas: 2, Claims: []corev1.PersistentVolumeClaim{cRWO},
				Volumes: []corev1.PersistentVolume{pvRWO}}},
		{name: "a single pod of a RWOP claim is fine", decision: Safe, reason: ReasonStorageCompatible,
			in: Input{Template: withData(false), CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{cRWOP},
				Volumes: []corev1.PersistentVolume{pvRWOP}}},
		{name: "inline hostPath is unsupported", decision: Unsupported, reason: ReasonUnsupportedStorageConfiguration,
			in: Input{Template: tmpl([]corev1.Volume{{Name: "h", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/x"}}}},
				[]corev1.VolumeMount{{Name: "h", MountPath: "/x"}}), CandidateReplicas: 1}},
		{name: "generic ephemeral volumes are per pod", decision: NotApplicable, reason: ReasonNoPersistentStorage,
			in: Input{Template: tmpl([]corev1.Volume{{Name: "e", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}}},
				[]corev1.VolumeMount{{Name: "e", MountPath: "/e"}}), CandidateReplicas: 3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Namespace = ns
			got := Evaluate(tc.in)
			if got.Decision != tc.decision || got.Reason != tc.reason {
				t.Fatalf("got %s/%s (%s), want %s/%s", got.Decision, got.Reason, got.Message, tc.decision, tc.reason)
			}
			if tc.stage != "" && (len(got.Problems) == 0 || got.Problems[0].Stage != tc.stage) {
				t.Fatalf("problems %+v, want first at stage %s", got.Problems, tc.stage)
			}
			if got.Blocks() != (tc.decision != Safe && tc.decision != NotApplicable) {
				t.Fatalf("Blocks() = %v for %s", got.Blocks(), got.Decision)
			}
			if !reflect.DeepEqual(got, Evaluate(tc.in)) {
				t.Fatal("not deterministic")
			}
		})
	}
}

func TestIdentityHidesHandles(t *testing.T) {
	_, pv := claim(ns, "data", rwo, "projects/secret-project/zones/z/disks/d1")
	id := pvIdentity(&pv)
	if strings.Contains(id, "secret-project") || !strings.HasPrefix(id, "csi/disk.csi.example/") {
		t.Fatalf("identity %q exposes the handle or lost the driver", id)
	}
	pv.Spec.PersistentVolumeSource = corev1.PersistentVolumeSource{ISCSI: &corev1.ISCSIPersistentVolumeSource{TargetPortal: "x", IQN: "y"}}
	if pvIdentity(&pv) != "" {
		t.Fatal("an unidentifiable source must not get an identity")
	}
}

func TestPendingClaims(t *testing.T) {
	pending := func(class *string) corev1.PersistentVolumeClaim {
		return corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "data", UID: "u-1"},
			Spec:   corev1.PersistentVolumeClaimSpec{AccessModes: rwo, StorageClassName: class},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}}
	}
	dyn := storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "standard"}, Provisioner: "rancher.io/local-path"}
	static := storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "static"}, Provisioner: noProvisioner}
	for _, tc := range []struct {
		name  string
		class *string
		want  Decision
	}{
		{"dynamic provisioning creates a new volume", new("standard"), Safe},
		{"no-provisioner class binds unknown storage", new("static"), Unknown},
		{"missing class", new("missing"), Unknown},
		{"no class", nil, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(Input{Namespace: ns, Template: withData(false), CandidateReplicas: 1,
				Claims: []corev1.PersistentVolumeClaim{pending(tc.class)}, Classes: []storagev1.StorageClass{dyn, static}})
			if got.Decision != tc.want {
				t.Fatalf("got %s (%s), want %s", got.Decision, got.Message, tc.want)
			}
		})
	}
}

func TestAccessAndModes(t *testing.T) {
	c, pv := claim(ns, "data", rwo, "h-1")
	block := corev1.PersistentVolumeBlock
	cb := *c.DeepCopy()
	cb.Spec.VolumeMode = &block
	base := Input{Namespace: ns, CandidateReplicas: 1, Claims: []corev1.PersistentVolumeClaim{c}, Volumes: []corev1.PersistentVolume{pv}}

	t.Run("sidecar write makes the volume writable", func(t *testing.T) {
		in := base
		in.Template = withData(true)
		in.Template.Spec.InitContainers = []corev1.Container{{Name: "sidecar", RestartPolicy: new(corev1.ContainerRestartPolicyAlways),
			VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/d"}}}}
		if got := Evaluate(in); got.Volumes[0].ReadOnly {
			t.Fatal("a writable sidecar mount must make the volume writable")
		}
	})
	t.Run("claim-level readOnly wins", func(t *testing.T) {
		in := base
		in.Template = withData(false)
		in.Template.Spec.Volumes[0].PersistentVolumeClaim.ReadOnly = true
		if got := Evaluate(in); !got.Volumes[0].ReadOnly {
			t.Fatal("persistentVolumeClaim.readOnly must make the volume read-only")
		}
	})
	t.Run("an unmounted claim still counts as written", func(t *testing.T) {
		in := base
		in.Template = tmpl([]corev1.Volume{pvcVolume("data")}, nil)
		if got := Evaluate(in); got.Volumes[0].ReadOnly {
			t.Fatal("an unmounted claim volume is attached read-write by the kubelet")
		}
	})
	t.Run("block volume mounted as filesystem", func(t *testing.T) {
		in := base
		in.Claims = []corev1.PersistentVolumeClaim{cb}
		in.Template = withData(false)
		if got := Evaluate(in); got.Reason != ReasonUnsupportedStorageConfiguration {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("raw block device", func(t *testing.T) {
		in := base
		in.Claims = []corev1.PersistentVolumeClaim{cb}
		in.Template = tmpl([]corev1.Volume{pvcVolume("data")}, nil)
		in.Template.Spec.Containers[0].VolumeDevices = []corev1.VolumeDevice{{Name: "data", DevicePath: "/dev/x"}}
		got := Evaluate(in)
		if got.Decision != Safe || got.Volumes[0].ReadOnly {
			t.Fatalf("got %s %+v", got.Decision, got.Volumes)
		}
	})
}

// TestDigestBindsStorageFacts is S10 at engine level: any change to the claim,
// its access modes or the mount's read-only flag gives a new digest; the pods
// using the storage do not.
func TestDigestBindsStorageFacts(t *testing.T) {
	c, pv := claim(ns, "data", rwx, "h-1")
	in := Input{Namespace: ns, Template: withData(true), CandidateReplicas: 1,
		Claims: []corev1.PersistentVolumeClaim{c}, Volumes: []corev1.PersistentVolume{pv}}
	d0 := Evaluate(in).Digest

	more := in
	more.Pods = []Pod{pod(ns, "x", "", "data", true)}
	if Evaluate(more).Digest != d0 {
		t.Fatal("pods must not change the digest")
	}
	rw := in
	rw.Template = withData(false)
	if Evaluate(rw).Digest == d0 {
		t.Fatal("read-only change must change the digest")
	}
	modes := in
	c2 := *c.DeepCopy()
	c2.Status.AccessModes = rwo
	modes.Claims = []corev1.PersistentVolumeClaim{c2}
	if Evaluate(modes).Digest == d0 {
		t.Fatal("access-mode change must change the digest")
	}
}
