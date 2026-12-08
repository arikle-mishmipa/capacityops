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

// IsTerminal reports whether the phase is final (no reservation is held).
func (p ReleasePhase) IsTerminal() bool {
	switch p {
	case PhaseCompleted, PhaseFailed, PhaseExpired, PhaseCancelled, PhaseSuperseded:
		return true
	}
	return false
}

// Decision is the outcome of a capacity evaluation.
// +kubebuilder:validation:Enum=Fits;Insufficient;Unknown;Unsupported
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
)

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
	CanaryName string `json:"canaryName"`
	// Checksum is the Flagger webhook checksum identifying the revision.
	Checksum string `json:"checksum"`
}

// ReleaseRequestSpec defines the desired release.
// The spec is immutable once created except for Cancel.
// +kubebuilder:validation:XValidation:rule="self.target == oldSelf.target && self.revision == oldSelf.revision",message="target and revision are immutable"
type ReleaseRequestSpec struct {
	// Target is the workload that holds the NEW pod template (the Green side;
	// for Flagger, the canary target Deployment).
	Target WorkloadReference `json:"target"`

	// Baseline is the production workload holding the OLD pod template (the Blue
	// side; for Flagger, the <target>-primary Deployment). Optional for Manual.
	// +optional
	Baseline *WorkloadReference `json:"baseline,omitempty"`

	// Revision identifies the exact release (Flagger checksum, image tag, git SHA...).
	// +kubebuilder:validation:MinLength=1
	Revision string `json:"revision"`

	// +kubebuilder:default=BlueGreen
	// +optional
	Strategy ReleaseStrategy `json:"strategy,omitempty"`

	// Replicas is the number of Green replicas. Defaults to the baseline's
	// current replica count (or the target's spec.replicas if no baseline).
	// +kubebuilder:validation:Minimum=1
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// +kubebuilder:default=Manual
	// +optional
	Source ReleaseSource `json:"source,omitempty"`

	// +optional
	Flagger *FlaggerReference `json:"flagger,omitempty"`

	// Cancel requests cancellation; any reservation is released.
	// +optional
	Cancel bool `json:"cancel,omitempty"`
}

// QuotaEvaluation is the result for one ResourceQuota and one resource name.
// Fits is evaluated as: Used + Reserved + Headroom + Required <= Hard.
type QuotaEvaluation struct {
	Quota    string              `json:"quota"`
	Resource corev1.ResourceName `json:"resource"`
	Hard     resource.Quantity   `json:"hard"`
	Used     resource.Quantity   `json:"used"`
	// Reserved is outstanding logical reservations of other releases.
	Reserved resource.Quantity `json:"reserved"`
	// Headroom is protected HPA growth.
	Headroom resource.Quantity `json:"headroom"`
	// Required is this release's peak demand.
	Required resource.Quantity `json:"required"`
	Fits     bool              `json:"fits"`
}

// Reservation is a logical (bookkeeping-only) claim on namespace quota.
// It does not prevent unmanaged workloads from consuming quota.
type Reservation struct {
	// Resources is the outstanding reserved amount (peak demand minus what
	// the release's own pods already consume).
	// +optional
	Resources corev1.ResourceList `json:"resources,omitempty"`
	// +optional
	ReservedAt *metav1.Time `json:"reservedAt,omitempty"`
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

	// TargetUID is the resolved UID of the target workload.
	// +optional
	TargetUID types.UID `json:"targetUID,omitempty"`

	// Required is the peak additional demand of this release.
	// +optional
	Required corev1.ResourceList `json:"required,omitempty"`
	// Green is the demand of the Green replicas.
	// +optional
	Green corev1.ResourceList `json:"green,omitempty"`
	// EstimatedSurge is the promotion rolling-update surge demand.
	// +optional
	EstimatedSurge corev1.ResourceList `json:"estimatedSurge,omitempty"`
	// ProtectedHeadroom is the HPA growth capacity protected in the namespace.
	// +optional
	ProtectedHeadroom corev1.ResourceList `json:"protectedHeadroom,omitempty"`
	// Available is the most constraining remaining quota per resource
	// (hard - used - other reservations), across all ResourceQuotas.
	// +optional
	Available corev1.ResourceList `json:"available,omitempty"`
	// Quotas lists per-quota per-resource results (only constraining entries).
	// +optional
	Quotas []QuotaEvaluation `json:"quotas,omitempty"`

	// +optional
	Reservation *Reservation `json:"reservation,omitempty"`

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
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Decision",type=string,JSONPath=`.status.decision`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.status.mode`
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
