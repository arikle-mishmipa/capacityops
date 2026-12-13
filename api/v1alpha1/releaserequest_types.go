/*
Copyright 2026 arikle-mishmipa.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// ReleasePhase is the lifecycle phase of a ReleaseRequest.
// +kubebuilder:validation:Enum=Requested;Queued;Approved;Deploying;Completed;Failed;Expired;Cancelled;Superseded
type ReleasePhase string

const (
	PhaseRequested  ReleasePhase = "Requested"
	PhaseQueued     ReleasePhase = "Queued"
	PhaseApproved   ReleasePhase = "Approved"
	PhaseDeploying  ReleasePhase = "Deploying"
	PhaseCompleted  ReleasePhase = "Completed"
	PhaseFailed     ReleasePhase = "Failed"
	PhaseExpired    ReleasePhase = "Expired"
	PhaseCancelled  ReleasePhase = "Cancelled"
	PhaseSuperseded ReleasePhase = "Superseded"
)

// IsTerminal reports whether the phase is final: no new decision will be made.
// A terminal release may still hold a reservation until its pods are gone (R2):
// a failed promotion leaves Green running (E10). Use the ReservationReleased
// condition, not the phase, to know whether capacity was given back.
func (p ReleasePhase) IsTerminal() bool {
	switch p {
	case PhaseCompleted, PhaseFailed, PhaseExpired, PhaseCancelled, PhaseSuperseded:
		return true
	}
	return false
}

// Decision is the outcome of a capacity evaluation.
// +kubebuilder:validation:Enum=Fits;Insufficient;Unsafe;Unknown;Unsupported
type Decision string

const (
	// DecisionFits means peak demand fits all applicable quotas.
	DecisionFits Decision = "Fits"
	// DecisionInsufficient means at least one quota dimension would be exceeded.
	DecisionInsufficient Decision = "Insufficient"
	// DecisionUnknown means inputs could not be read (API error, missing workload).
	DecisionUnknown Decision = "Unknown"
	// DecisionUnsupported means a quota or mutation cannot be evaluated reliably
	// (e.g. scoped quotas, extended resources, unknown admission mutations).
	DecisionUnsupported Decision = "Unsupported"
	// DecisionUnsafe means capacity fits but a preflight check found the
	// release unsafe (the storage preflight, architecture §5.10).
	DecisionUnsafe Decision = "Unsafe"
)

// ReleaseStrategy is the deployment strategy of a release.
// +kubebuilder:validation:Enum=BlueGreen;RollingUpdate
type ReleaseStrategy string

const (
	StrategyBlueGreen     ReleaseStrategy = "BlueGreen"
	StrategyRollingUpdate ReleaseStrategy = "RollingUpdate"
)

// ReleaseSource identifies who created the ReleaseRequest.
// +kubebuilder:validation:Enum=Manual;Flagger
type ReleaseSource string

const (
	SourceManual  ReleaseSource = "Manual"
	SourceFlagger ReleaseSource = "Flagger"
)

// Condition types.
const (
	ConditionCapacityAvailable = "CapacityAvailable"
	ConditionApproved          = "Approved"
	ConditionReserved          = "Reserved"
	ConditionCapacityConflict  = "CapacityConflict"
	// ConditionReservationReleased is True once no pod of the release remains
	// and its reservation was removed from the ledger.
	ConditionReservationReleased = "ReservationReleased"
	// ConditionStorageSafe is the storage preflight outcome: True when the
	// release uses no persistent storage or its access is compatible.
	ConditionStorageSafe = "StorageSafe"
	// ConditionPromoted is True once CapacityOps saw Flagger promote this
	// revision: the Canary was Promoting or Finalising while it was the live
	// target template. A later revision then does not turn the request into
	// Superseded: it is reported as Completed (or Failed).
	ConditionPromoted = "Promoted"
)

// Reason codes set by the ReleaseRequest controller (status.reasonCode and
// condition reasons), in addition to the capacity engine's reason codes. They
// form a bounded set and may be used as metric labels.
const (
	ReasonNoPolicy              = "NoPolicy"
	ReasonPolicyConflict        = "PolicyConflict"
	ReasonQueuedBehind          = "QueuedBehind"
	ReasonConcurrencyLimit      = "ConcurrencyLimit"
	ReasonLedgerFull            = "LedgerFull"
	ReasonQueueTimeout          = "QueueTimeout"
	ReasonApprovalExpired       = "ApprovalExpired"
	ReasonCancelled             = "Cancelled"
	ReasonSuperseded            = "Superseded"
	ReasonTargetMismatch        = "TargetMismatch"
	ReasonTargetNotFound        = "TargetNotFound"
	ReasonDuplicateRequest      = "DuplicateRequest"
	ReasonReserved              = "Reserved"
	ReasonRolloutStarted        = "RolloutStarted"
	ReasonRolloutQuiescent      = "RolloutQuiescent"
	ReasonAuditMode             = "AuditMode"
	ReasonApprovalRevoked       = "ApprovalRevoked"
	ReasonBindingChanged        = "BindingChanged"
	ReasonCapacityConflict      = "CapacityConflict"
	ReasonNoConflict            = "NoConflict"
	ReasonReservationLost       = "ReservationLost"
	ReasonReleaseNotSafeYet     = "PodsRemain"
	ReasonReservationReleased   = "Released"
	ReasonApprovalWithoutLedger = "ApprovalWithoutReservation"
	// Flagger lifecycle (Phase D).
	ReasonCanarySucceeded      = "CanarySucceeded"
	ReasonCanaryFailed         = "CanaryFailed"
	ReasonCanaryNotFound       = "CanaryNotFound"
	ReasonFlaggerNotInstalled  = "FlaggerNotInstalled"
	ReasonStorageConflict      = "StorageConflict"
	ReasonPromotionHeld        = "PromotionHeld"
	ReasonRevisionUnauthorized = "RevisionNotAuthorized"
	ReasonPromotionObserved    = "PromotionObserved"
)

// StorageDecision is the outcome of the storage safety preflight.
// +kubebuilder:validation:Enum=NotApplicable;Safe;Conflict;Unknown;Unsupported
type StorageDecision string

// Storage preflight decisions.
const (
	StorageNotApplicable StorageDecision = "NotApplicable"
	StorageSafe          StorageDecision = "Safe"
	StorageConflict      StorageDecision = "Conflict"
	StorageUnknown       StorageDecision = "Unknown"
	StorageUnsupported   StorageDecision = "Unsupported"
)

// StorageAssessment is the result of the read-only storage safety preflight
// (architecture §5.10). It checks Kubernetes API-level access compatibility
// (access modes, read-only mounts, shared underlying volumes). It never
// evaluates application data compatibility, locking, replication or
// migration safety, and it says nothing about storage-driver behaviour.
type StorageAssessment struct {
	Decision StorageDecision `json:"decision"`
	// ReasonCode is a stable code, e.g. "SharedWritableVolume".
	// +kubebuilder:validation:MaxLength=64
	ReasonCode string `json:"reasonCode"`
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message"`
	// Digest hashes the storage facts the assessment depends on.
	// +kubebuilder:validation:MaxLength=80
	// +optional
	Digest string `json:"digest,omitempty"`
	// Volumes lists the new template's persistent volumes.
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Volumes []StorageVolume `json:"volumes,omitempty"`
	// Conflicts lists the problems found, worst first.
	// +kubebuilder:validation:MaxItems=16
	// +optional
	Conflicts []StorageIssue `json:"conflicts,omitempty"`
}

// StorageVolume describes one persistent volume of the new template.
type StorageVolume struct {
	// Volume is the pod volume name.
	// +kubebuilder:validation:MaxLength=63
	Volume string `json:"volume"`
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Claim string `json:"claim,omitempty"`
	// +kubebuilder:validation:MaxLength=253
	// +optional
	PersistentVolume string `json:"persistentVolume,omitempty"`
	// +kubebuilder:validation:MaxLength=253
	// +optional
	StorageClass string `json:"storageClass,omitempty"`
	// Identity names the underlying storage without exposing it: the CSI
	// driver (or volume source type) and a hash of the volume handle.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Identity string `json:"identity,omitempty"`
	// +kubebuilder:validation:MaxItems=4
	// +optional
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
	// +kubebuilder:validation:MaxLength=16
	// +optional
	VolumeMode string `json:"volumeMode,omitempty"`
	// ReadOnly is true when the new template only reads the volume.
	ReadOnly bool `json:"readOnly"`
	// Users is the largest number of pods that would use the storage at the
	// same time during the rollout, including planned pods.
	// +optional
	Users int32 `json:"users,omitempty"`
}

// StorageIssue is one storage problem found by the preflight.
type StorageIssue struct {
	// +kubebuilder:validation:MaxLength=64
	ReasonCode string `json:"reasonCode"`
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Volume string `json:"volume,omitempty"`
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Identity string `json:"identity,omitempty"`
	// Stage is the first rollout stage at which the problem occurs.
	// +optional
	Stage StageName `json:"stage,omitempty"`
	// Users lists up to 8 pods (and planned pods) that would share the storage.
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Users []string `json:"users,omitempty"`
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message"`
}

// WorkloadReference identifies a namespaced workload. Only apps/v1 Deployment
// is supported in v1alpha1.
type WorkloadReference struct {
	// +kubebuilder:default="apps/v1"
	// +optional
	APIVersion string `json:"apiVersion,omitempty"`
	// +kubebuilder:validation:Enum=Deployment
	// +kubebuilder:default=Deployment
	// +optional
	Kind string `json:"kind,omitempty"`
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// UID pins the exact object; if set and it does not match, the request fails.
	// +optional
	UID types.UID `json:"uid,omitempty"`
}

// FlaggerReference links a ReleaseRequest to a Flagger Canary.
type FlaggerReference struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	CanaryName string `json:"canaryName"`
	// Checksum is the checksum Flagger sent to the confirm-rollout webhook. It is
	// informational only: it often names the PREVIOUS revision (E1) and is never
	// used as the release identity (D8, D20).
	// +kubebuilder:validation:MaxLength=128
	// +optional
	Checksum string `json:"checksum,omitempty"`
}

// ReleaseRequestSpec defines the desired release. The whole spec is immutable
// after creation, except cancel, which may only change from false to true (D20).
// An approval is bound to exactly this spec and to the identity CapacityOps
// computes from the live workload (status.identity).
// +kubebuilder:validation:XValidation:rule="self.target == oldSelf.target",message="target is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.baseline) == has(oldSelf.baseline) && (!has(self.baseline) || self.baseline == oldSelf.baseline)",message="baseline is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.revision) == has(oldSelf.revision) && (!has(self.revision) || self.revision == oldSelf.revision)",message="revision is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.expectedIdentity) == has(oldSelf.expectedIdentity) && (!has(self.expectedIdentity) || self.expectedIdentity == oldSelf.expectedIdentity)",message="expectedIdentity is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.strategy) == has(oldSelf.strategy) && (!has(self.strategy) || self.strategy == oldSelf.strategy)",message="strategy is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.replicas) == has(oldSelf.replicas) && (!has(self.replicas) || self.replicas == oldSelf.replicas)",message="replicas is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.source) == has(oldSelf.source) && (!has(self.source) || self.source == oldSelf.source)",message="source is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.flagger) == has(oldSelf.flagger) && (!has(self.flagger) || self.flagger == oldSelf.flagger)",message="flagger is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.cancel) || !oldSelf.cancel || (has(self.cancel) && self.cancel)",message="cancel cannot be reverted"
// +kubebuilder:validation:XValidation:rule="!has(self.source) || self.source != 'Flagger' || has(self.flagger)",message="flagger is required when source is Flagger"
type ReleaseRequestSpec struct {
	// Target is the workload that holds the NEW pod template (the Green side;
	// for Flagger, the canary target Deployment).
	Target WorkloadReference `json:"target"`

	// Baseline is the production workload holding the OLD pod template (the Blue
	// side; for Flagger, the <target>-primary Deployment). Optional for Manual.
	// +optional
	Baseline *WorkloadReference `json:"baseline,omitempty"`

	// Revision is a human-readable label for the release (image tag, Git SHA).
	// It is NOT the release identity: CapacityOps computes that from the live
	// workload specification (status.identity.revision).
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Revision string `json:"revision,omitempty"`

	// ExpectedIdentity pins the release to one exact workload specification.
	// When set, CapacityOps evaluates the release only while the live target's
	// computed identity equals this value; otherwise the release is superseded.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	// +optional
	ExpectedIdentity string `json:"expectedIdentity,omitempty"`

	// +kubebuilder:default=BlueGreen
	// +optional
	Strategy ReleaseStrategy `json:"strategy,omitempty"`

	// Replicas overrides the number of Green replicas. By default CapacityOps
	// uses the replica count the deployment tool will actually start with
	// (for Flagger: target replicas, else primary replicas without HPA, else
	// HPA minReplicas).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// +kubebuilder:default=Manual
	// +optional
	Source ReleaseSource `json:"source,omitempty"`

	// +optional
	Flagger *FlaggerReference `json:"flagger,omitempty"`

	// Cancel requests cancellation. It cannot be reverted. A reservation is
	// released once no pod of the release remains.
	// +optional
	Cancel bool `json:"cancel,omitempty"`
}

// ReleaseIdentity is the deterministic identity CapacityOps computed for the release.
type ReleaseIdentity struct {
	// Revision hashes the canonical workload specification: pod template,
	// rollout strategy, whether replicas is set, and tracked configuration.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	Revision string `json:"revision"`
	// DemandDigest hashes the effective per-pod quota charge and replica counts.
	// It changes when LimitRange defaults, RuntimeClass overhead or replica
	// counts change, even if the workload did not.
	// +kubebuilder:validation:Pattern=`^sha256:[0-9a-f]{64}$`
	DemandDigest string `json:"demandDigest"`
}

// StageName names a rollout stage with its own capacity demand.
// +kubebuilder:validation:Enum=Candidate;Validation;Promotion;Rollback;Cleanup
type StageName string

// Rollout stages, in order.
const (
	StageCandidate  StageName = "Candidate"
	StageValidation StageName = "Validation"
	StagePromotion  StageName = "Promotion"
	StageRollback   StageName = "Rollback"
	StageCleanup    StageName = "Cleanup"
)

// StageDemand is the additional quota charge of one rollout stage, relative to
// the usage before the release started.
type StageDemand struct {
	Name StageName `json:"name"`
	// Additional is the stage's peak additional charge, by quota resource name.
	// +optional
	Additional corev1.ResourceList `json:"additional,omitempty"`
	// Reserved is true when this stage is part of the approval (policy).
	Reserved bool `json:"reserved"`
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Description string `json:"description,omitempty"`
}

// ConstraintStatus is how one constraint and resource was treated.
// +kubebuilder:validation:Enum=Evaluated;NotAffected;SkippedByPolicy;Unsupported;Unknown
type ConstraintStatus string

// Constraint statuses.
const (
	ConstraintEvaluated       ConstraintStatus = "Evaluated"
	ConstraintNotAffected     ConstraintStatus = "NotAffected"
	ConstraintSkippedByPolicy ConstraintStatus = "SkippedByPolicy"
	ConstraintUnsupported     ConstraintStatus = "Unsupported"
	ConstraintUnknown         ConstraintStatus = "Unknown"
)

// ConstraintEvaluation is the result for one capacity constraint (a quota
// domain such as a ResourceQuota) and one resource name. For Evaluated entries:
// Remaining = Hard - Used - Reserved - Headroom - Required, and Fits is
// Remaining >= 0.
type ConstraintEvaluation struct {
	// Domain identifies the constraint, e.g. "ResourceQuota/team-a/compute".
	// +kubebuilder:validation:MaxLength=512
	Domain   string              `json:"domain"`
	Resource corev1.ResourceName `json:"resource"`
	Status   ConstraintStatus    `json:"status"`
	// +optional
	Hard *resource.Quantity `json:"hard,omitempty"`
	// +optional
	Used *resource.Quantity `json:"used,omitempty"`
	// Reserved is outstanding reservations of other releases.
	// +optional
	Reserved *resource.Quantity `json:"reserved,omitempty"`
	// Headroom is protected production HPA growth.
	// +optional
	Headroom *resource.Quantity `json:"headroom,omitempty"`
	// Required is this release's outstanding peak demand.
	// +optional
	Required *resource.Quantity `json:"required,omitempty"`
	// +optional
	Remaining *resource.Quantity `json:"remaining,omitempty"`
	// +optional
	Fits *bool `json:"fits,omitempty"`
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Message string `json:"message,omitempty"`
}

// ConstraintReference names one constraint and resource.
type ConstraintReference struct {
	// +kubebuilder:validation:MaxLength=512
	Domain   string              `json:"domain"`
	Resource corev1.ResourceName `json:"resource"`
}

// FindingKind classifies a finding attached to a decision.
// +kubebuilder:validation:Enum=Assumption;Unsupported;Invalid;Info
type FindingKind string

// Finding kinds.
const (
	FindingAssumption  FindingKind = "Assumption"
	FindingUnsupported FindingKind = "Unsupported"
	FindingInvalid     FindingKind = "Invalid"
	FindingInfo        FindingKind = "Info"
)

// Finding is an assumption, limitation or problem behind a decision.
type Finding struct {
	Kind FindingKind `json:"kind"`
	// Code is a stable machine-readable identifier, e.g. "PodLevelResources".
	// +kubebuilder:validation:MaxLength=64
	Code string `json:"code"`
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message"`
}

// Reservation mirrors this release's entry in the authoritative ledger
// (CapacityPolicy status, D12). It is a copy for humans: it never authorizes a
// rollout by itself, and it does not prevent unmanaged workloads from
// consuming quota.
type Reservation struct {
	// ID is the ledger entry ID.
	// +kubebuilder:validation:MaxLength=80
	// +optional
	ID string `json:"id,omitempty"`
	// Policy is the CapacityPolicy whose ledger holds the entry.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Policy string `json:"policy,omitempty"`
	// +optional
	State ReservationState `json:"state,omitempty"`
	// Resources is the outstanding reserved amount (peak demand minus what
	// the release's own pods already consume).
	// +optional
	Resources corev1.ResourceList `json:"resources,omitempty"`
	// Peak is the reserved peak over the reserved rollout stages.
	// +optional
	Peak corev1.ResourceList `json:"peak,omitempty"`
	// +optional
	ReservedAt *metav1.Time `json:"reservedAt,omitempty"`
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
}

// ReleaseRequestStatus defines the observed state of ReleaseRequest.
type ReleaseRequestStatus struct {
	// +optional
	Phase ReleasePhase `json:"phase,omitempty"`
	// +optional
	Decision Decision `json:"decision,omitempty"`
	// Mode is the enforcement mode that applied to the last evaluation.
	// +optional
	Mode EnforcementMode `json:"mode,omitempty"`
	// Policy is the name of the CapacityPolicy that applied.
	// +optional
	Policy string `json:"policy,omitempty"`
	// Reason is a human-readable explanation of the decision.
	// +optional
	Reason string `json:"reason,omitempty"`

	// ReasonCode is a stable machine-readable reason, e.g. "InsufficientQuota".
	// +kubebuilder:validation:MaxLength=64
	// +optional
	ReasonCode string `json:"reasonCode,omitempty"`

	// TargetUID is the resolved UID of the target workload.
	// +optional
	TargetUID types.UID `json:"targetUID,omitempty"`

	// Identity is the release identity CapacityOps computed (D20).
	// +optional
	Identity *ReleaseIdentity `json:"identity,omitempty"`

	// CandidateReplicas is the number of Green pods the deployment tool starts.
	// +optional
	CandidateReplicas *int32 `json:"candidateReplicas,omitempty"`
	// CandidatePodCharge is the quota charge of one Green pod, by quota resource
	// name, after LimitRange defaults and RuntimeClass overhead.
	// +optional
	CandidatePodCharge corev1.ResourceList `json:"candidatePodCharge,omitempty"`

	// Stages lists the additional demand of each rollout stage.
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Stages []StageDemand `json:"stages,omitempty"`
	// Required is the outstanding peak demand that the approval reserves
	// (the maximum over reserved stages, minus what the release already uses).
	// +optional
	Required corev1.ResourceList `json:"required,omitempty"`
	// ProtectedHeadroom is the production HPA growth capacity protected in the
	// namespace (largest value over all constraints, per resource).
	// +optional
	ProtectedHeadroom corev1.ResourceList `json:"protectedHeadroom,omitempty"`
	// Available is the smallest remaining capacity per resource over all
	// evaluated constraints, before this release (hard - used - reserved -
	// headroom). Constraints are never summed.
	// +optional
	Available corev1.ResourceList `json:"available,omitempty"`
	// Constraints lists the result per constraint and resource.
	// +kubebuilder:validation:MaxItems=128
	// +optional
	Constraints []ConstraintEvaluation `json:"constraints,omitempty"`
	// LimitingConstraint is the constraint with the least remaining capacity
	// relative to its hard limit (the first one to fail).
	// +optional
	LimitingConstraint *ConstraintReference `json:"limitingConstraint,omitempty"`
	// Findings lists assumptions, unsupported inputs and invalid inputs.
	// Approval never implies the pods will schedule: node capacity is not evaluated.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Findings []Finding `json:"findings,omitempty"`

	// Storage is the storage safety preflight result.
	// +optional
	Storage *StorageAssessment `json:"storage,omitempty"`

	// +optional
	Reservation *Reservation `json:"reservation,omitempty"`

	// QueuePosition is the 1-based position among this namespace's waiting
	// requests (FIFO by creation time, then name, then UID).
	// +optional
	QueuePosition *int32 `json:"queuePosition,omitempty"`
	// +optional
	QueuedAt *metav1.Time `json:"queuedAt,omitempty"`
	// +optional
	ApprovedAt *metav1.Time `json:"approvedAt,omitempty"`
	// ApprovalExpiresAt is when an unused approval lapses.
	// +optional
	ApprovalExpiresAt *metav1.Time `json:"approvalExpiresAt,omitempty"`
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
	// +optional
	LastEvaluatedAt *metav1.Time `json:"lastEvaluatedAt,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=rr
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.spec.target.name`
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=`.spec.revision`
// +kubebuilder:printcolumn:name="Identity",type=string,JSONPath=`.status.identity.revision`,priority=1
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Decision",type=string,JSONPath=`.status.decision`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.status.mode`
// +kubebuilder:printcolumn:name="Limit",type=string,JSONPath=`.status.limitingConstraint.resource`,priority=1
// +kubebuilder:printcolumn:name="Storage",type=string,JSONPath=`.status.storage.decision`,priority=1
// +kubebuilder:printcolumn:name="Queue",type=integer,JSONPath=`.status.queuePosition`,priority=1
// +kubebuilder:printcolumn:name="Reservation",type=string,JSONPath=`.status.reservation.state`,priority=1
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.reason`,priority=0
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ReleaseRequest is the Schema for the releaserequests API.
type ReleaseRequest struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`
	// +required
	Spec ReleaseRequestSpec `json:"spec"`
	// +optional
	Status ReleaseRequestStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ReleaseRequestList contains a list of ReleaseRequest.
type ReleaseRequestList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ReleaseRequest `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &ReleaseRequest{}, &ReleaseRequestList{})
		return nil
	})
}
