/*
Copyright 2026 arikle-mishmipa.
*/

// Package storage is the persistent-storage safety preflight (architecture
// §5.10). Like internal/capacity it is pure: it receives normalized snapshots
// of the new pod template, claims, volumes, storage classes and pods, makes no
// API call and reads no clock, and returns a deterministic result.
//
// It checks Kubernetes API-level access compatibility only: whether the pods
// that would use the same underlying storage at the same time during a rollout
// are allowed to by the volume's access modes and their read-only mounts. It
// never evaluates application data compatibility (schemas, file formats,
// locking, replication, quorum, migrations or rollback safety), and it says
// nothing about storage-driver behaviour.
package storage

import (
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
)

// Decision is the preflight outcome. Only NotApplicable and Safe let a release
// through in enforce mode; Unknown and Unsupported fail closed.
type Decision string

// Decisions.
const (
	NotApplicable Decision = "NotApplicable"
	Safe          Decision = "Safe"
	Conflict      Decision = "Conflict"
	Unknown       Decision = "Unknown"
	Unsupported   Decision = "Unsupported"
)

// Reason is a stable machine-readable reason code.
type Reason string

// Reason codes. They form a bounded set (usable as metric labels).
const (
	ReasonNoPersistentStorage = Reason("NoPersistentStorage")
	ReasonStorageCompatible   = Reason("StorageCompatible")
	// ReasonSharedWritableVolume: more than one pod would use the storage at
	// once and at least one writes (RWX or RWO).
	ReasonSharedWritableVolume = Reason("SharedWritableVolume")
	// ReasonExclusiveVolumeConflict: ReadWriteOncePod storage needed by more
	// than one pod, whether they write or not.
	ReasonExclusiveVolumeConflict = Reason("ExclusiveVolumeConflict")
	// ReasonPotentialMultiAttachConflict: ReadWriteOnce storage read by more
	// than one pod; it attaches to one node only, so pods on other nodes fail.
	ReasonPotentialMultiAttachConflict = Reason("PotentialMultiAttachConflict")
	// ReasonUnknownStorageIdentity: a claim or its volume cannot be resolved
	// to an identifiable underlying storage.
	ReasonUnknownStorageIdentity = Reason("UnknownStorageIdentity")
	// ReasonUnsupportedStorageConfiguration: a volume type or mount the
	// preflight cannot evaluate (inline host or network volumes, a block
	// volume mounted as a filesystem, and the like).
	ReasonUnsupportedStorageConfiguration = Reason("UnsupportedStorageConfiguration")
	// ReasonStorageCompatibilityUnknown: the storage is identified but its
	// access compatibility cannot be established (no access modes).
	ReasonStorageCompatibilityUnknown = Reason("StorageCompatibilityUnknown")
)

// Stage is the rollout stage at which pods share the storage.
type Stage string

// Stages checked.
const (
	StageCandidate Stage = "Candidate"
	StagePromotion Stage = "Promotion"
)

// Input is a normalized snapshot. The loader fills it from fresh reads.
type Input struct {
	// Namespace of the release.
	Namespace string
	// Template is the new pod template.
	Template corev1.PodTemplateSpec
	// CandidateReplicas is the number of new-template pods that run next to
	// production in the first stage (BlueGreen: Green's start replicas;
	// RollingUpdate: the new pods next to the old ones).
	CandidateReplicas int32
	// PromotionReplicas is the number of additional new-template pods during
	// promotion while the first-stage pods still run (BlueGreen: the new
	// production pods; RollingUpdate: 0).
	PromotionReplicas int32
	// Claims are the namespace's claims and those of namespaces whose volumes
	// alias the release's storage.
	Claims  []corev1.PersistentVolumeClaim
	Volumes []corev1.PersistentVolume
	Classes []storagev1.StorageClass
	// Pods are the existing pods that reference claims, in the same namespaces.
	Pods []Pod
}

// Pod is an existing pod with its resolved owner.
type Pod struct {
	Pod *corev1.Pod
	// Owner names the controlling workload for diagnostics, e.g. "StatefulSet/db".
	Owner string
	// Candidate marks a pod of the new template itself. It is already
	// counted in the plan (CandidateReplicas), so it is not another user.
	Candidate bool
}

// Volume describes one persistent volume of the new template.
type Volume struct {
	Name           string
	Claim          string
	ClaimNamespace string
	PV             string
	StorageClass   string
	Identity       string
	AccessModes    []corev1.PersistentVolumeAccessMode
	VolumeMode     corev1.PersistentVolumeMode
	ReadOnly       bool
	Users          int32
}

// Problem is one storage problem.
type Problem struct {
	Reason   Reason
	Volume   string
	Identity string
	Stage    Stage
	Users    []string
	Message  string
}

// FindingKind classifies a finding.
type FindingKind string

// Finding kinds (same meaning as in internal/capacity).
const (
	FindingAssumption FindingKind = "Assumption"
	FindingInfo       FindingKind = "Info"
)

// Finding is an assumption or note behind the result.
type Finding struct {
	Kind    FindingKind
	Code    string
	Message string
}

// Result is the preflight outcome.
type Result struct {
	Decision Decision
	Reason   Reason
	Message  string
	// Digest hashes the storage facts of the new template (claims, bound
	// volumes, identities, access and volume modes, read-only mounts), not
	// the pods. Evidence bound to it is invalidated by any change to them.
	Digest   string
	Volumes  []Volume
	Problems []Problem
	Findings []Finding
}

// Blocks reports whether the result must stop a release in enforce mode.
func (r Result) Blocks() bool { return r.Decision != NotApplicable && r.Decision != Safe }
