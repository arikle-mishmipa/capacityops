/*
Copyright 2026 arikle-mishmipa.
*/

package v1alpha1

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// EnforcementMode controls what CapacityOps does when a release does not fit.
// +kubebuilder:validation:Enum=audit;enforce
type EnforcementMode string

const (
	// ModeAudit reports capacity violations but never blocks a release.
	ModeAudit EnforcementMode = "audit"
	// ModeEnforce queues releases that do not fit, and refuses approval when
	// capacity cannot be evaluated reliably (fail-closed for new managed rollouts).
	ModeEnforce EnforcementMode = "enforce"
)

// ProtectionMode selects how much scale-out capacity is protected for
// production workloads that have a HorizontalPodAutoscaler (D14).
// +kubebuilder:validation:Enum=None;NextScaleUp;MaxReplicas;FixedReplicas;Percentage
type ProtectionMode string

const (
	// ProtectionNone protects no HPA growth.
	ProtectionNone ProtectionMode = "None"
	// ProtectionNextScaleUp protects the next scale-up step the HPA is allowed to
	// take from its current size, following its behavior (policies, selectPolicy,
	// disabled scale-up) and min/max replicas. It does NOT guarantee that
	// production can grow to maxReplicas during a rollout.
	ProtectionNextScaleUp ProtectionMode = "NextScaleUp"
	// ProtectionMaxReplicas protects growth from the current size up to maxReplicas.
	ProtectionMaxReplicas ProtectionMode = "MaxReplicas"
	// ProtectionFixedReplicas protects Replicas extra pods, capped at maxReplicas.
	ProtectionFixedReplicas ProtectionMode = "FixedReplicas"
	// ProtectionPercentage protects ceil(current x Percentage / 100) extra pods,
	// capped at maxReplicas.
	ProtectionPercentage ProtectionMode = "Percentage"
)

// ResourceValidation selects which quota dimensions are validated. A quota
// dimension that is turned off is reported as skipped, never silently ignored.
type ResourceValidation struct {
	// CPU validates requests.cpu / cpu / limits.cpu quotas.
	// +kubebuilder:default=true
	// +optional
	CPU *bool `json:"cpu,omitempty"`
	// Memory validates requests.memory / memory / limits.memory quotas.
	// +kubebuilder:default=true
	// +optional
	Memory *bool `json:"memory,omitempty"`
	// EphemeralStorage validates requests.ephemeral-storage / ephemeral-storage /
	// limits.ephemeral-storage quotas.
	// +kubebuilder:default=true
	// +optional
	EphemeralStorage *bool `json:"ephemeralStorage,omitempty"`
	// Pods validates the pods and count/pods quotas.
	// +kubebuilder:default=true
	// +optional
	Pods *bool `json:"pods,omitempty"`
	// Limits also validates limits.* quotas (requests are validated when the
	// dimension is enabled).
	// +kubebuilder:default=true
	// +optional
	Limits *bool `json:"limits,omitempty"`
}

// HPAProtectionPolicy protects capacity that production workloads need to scale out.
// +kubebuilder:validation:XValidation:rule="!has(self.mode) || self.mode != 'FixedReplicas' || has(self.replicas)",message="replicas is required when mode is FixedReplicas"
// +kubebuilder:validation:XValidation:rule="!has(self.replicas) || (has(self.mode) && self.mode == 'FixedReplicas')",message="replicas is only allowed when mode is FixedReplicas"
// +kubebuilder:validation:XValidation:rule="!has(self.mode) || self.mode != 'Percentage' || has(self.percentage)",message="percentage is required when mode is Percentage"
// +kubebuilder:validation:XValidation:rule="!has(self.percentage) || (has(self.mode) && self.mode == 'Percentage')",message="percentage is only allowed when mode is Percentage"
type HPAProtectionPolicy struct {
	// Mode selects the protection model. NextScaleUp gives limited protection
	// (one scale-up step), not growth to maxReplicas.
	// +kubebuilder:default=NextScaleUp
	// +optional
	Mode ProtectionMode `json:"mode,omitempty"`
	// Replicas is the number of extra pods protected per HPA when Mode is FixedReplicas.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10000
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
	// Percentage of current replicas protected per HPA when Mode is Percentage.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	Percentage *int32 `json:"percentage,omitempty"`
}

// PromotionPolicy controls whether demand after the candidate stage is part of
// the approval.
type PromotionPolicy struct {
	// Reserve includes promotion, rollback and cleanup demand in the approval
	// (the peak over all rollout stages). When false only the candidate stage is
	// checked, and a promotion may later be refused by quota (R7).
	// +kubebuilder:default=true
	// +optional
	Reserve *bool `json:"reserve,omitempty"`
}

// CapacityPolicySpec defines capacity governance for a set of namespaces.
// +kubebuilder:validation:XValidation:rule="!has(self.queueTimeout) || duration(self.queueTimeout) >= duration('1s')",message="queueTimeout must be at least 1s"
// +kubebuilder:validation:XValidation:rule="!has(self.approvalTTL) || (duration(self.approvalTTL) >= duration('1s') && duration(self.approvalTTL) <= duration('24h'))",message="approvalTTL must be between 1s and 24h"
type CapacityPolicySpec struct {
	// NamespaceSelector selects the namespaces this policy governs.
	// An empty selector matches all namespaces. In the MVP a namespace must be
	// governed by exactly one policy (D15).
	NamespaceSelector metav1.LabelSelector `json:"namespaceSelector"`

	// Mode is audit (report only, no gate webhook needed: D10) or enforce
	// (queue releases that do not fit).
	// +kubebuilder:default=audit
	// +optional
	Mode EnforcementMode `json:"mode,omitempty"`

	// Resources selects the quota dimensions to validate.
	// +kubebuilder:default={}
	// +optional
	Resources ResourceValidation `json:"resources,omitempty"`

	// HPAProtection protects production HPA scale-out capacity.
	// +kubebuilder:default={}
	// +optional
	HPAProtection HPAProtectionPolicy `json:"hpaProtection,omitempty"`

	// Promotion controls whether post-candidate demand is reserved.
	// +kubebuilder:default={}
	// +optional
	Promotion PromotionPolicy `json:"promotion,omitempty"`

	// MaxConcurrentRollouts is the maximum number of approved or deploying
	// managed releases per namespace.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	MaxConcurrentRollouts int32 `json:"maxConcurrentRollouts,omitempty"`

	// QueueTimeout is how long a release may stay Queued before it is marked Failed.
	// +kubebuilder:default="1h"
	// +optional
	QueueTimeout *metav1.Duration `json:"queueTimeout,omitempty"`

	// ApprovalTTL is how long an approval (and its reservation) stays valid if
	// the rollout does not start deploying.
	// +kubebuilder:default="10m"
	// +optional
	ApprovalTTL *metav1.Duration `json:"approvalTTL,omitempty"`

	// BreakGlass lists emergency grants. A grant lifts the revision lock (the
	// admission policy that refuses template changes and deletion of a target
	// with an open reservation) for one workload, or for every workload of one
	// namespace, until it expires. It never removes a reservation. Adding a
	// grant needs the "create" permission on the virtual resource
	// "breakglasses" in the grant's namespace, and requestedBy must be the
	// requesting user; the capacityops-breakglass admission policy checks both.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +optional
	BreakGlass []BreakGlassGrant `json:"breakGlass,omitempty"`
}

// MaxBreakGlassTTL is the longest a break-glass grant may stay valid after
// CapacityOps first observes it. A grant whose expiresAt lies further ahead
// is marked Invalid and is not honored.
const MaxBreakGlassTTL = 24 * time.Hour

// BreakGlassGrant is one emergency exception to the revision lock.
type BreakGlassGrant struct {
	// Name identifies the grant.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`
	// Namespace the grant applies to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`
	// Workload is the Deployment the grant applies to. Empty means every
	// locked Deployment of the namespace.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Workload string `json:"workload,omitempty"`
	// Reason is the mandatory justification, kept as audit evidence.
	// +kubebuilder:validation:MinLength=10
	// +kubebuilder:validation:MaxLength=1024
	Reason string `json:"reason"`
	// RequestedBy is the user who added the grant. Admission requires it to
	// equal the requesting user.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RequestedBy string `json:"requestedBy"`
	// ExpiresAt ends the grant. CapacityOps marks the grant Expired then; at
	// most MaxBreakGlassTTL (24h) after CapacityOps first observes it.
	ExpiresAt metav1.Time `json:"expiresAt"`
}

// BreakGlassState is the observed state of a grant.
// +kubebuilder:validation:Enum=Active;Expired;Invalid
type BreakGlassState string

const (
	// BreakGlassActive: the grant is honored.
	BreakGlassActive BreakGlassState = "Active"
	// BreakGlassExpired: expiresAt has passed; the grant is no longer honored.
	BreakGlassExpired BreakGlassState = "Expired"
	// BreakGlassInvalid: the grant asks for more than MaxBreakGlassTTL, or
	// changed after it was observed; it is not honored.
	BreakGlassInvalid BreakGlassState = "Invalid"
)

// BreakGlassStatus is CapacityOps' observation of one grant. The revision
// lock honors a grant unless its status says Expired or Invalid, so a grant
// works while CapacityOps is down (an expired grant then stays usable until
// CapacityOps is back: R33).
type BreakGlassStatus struct {
	// +kubebuilder:validation:MaxLength=63
	Name  string          `json:"name"`
	State BreakGlassState `json:"state"`
	// FirstObserved is when CapacityOps first saw the grant.
	FirstObserved metav1.Time `json:"firstObserved"`
	// Digest identifies the grant's content when first observed.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Digest string `json:"digest,omitempty"`
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Message string `json:"message,omitempty"`
}

// MaxLedgerEntries bounds the reservation ledger of one CapacityPolicy. The
// schema enforces it too, so a status write can never exceed it.
const MaxLedgerEntries = 256

// ReservationState is the lifecycle state of a ledger reservation.
// +kubebuilder:validation:Enum=Reserved;Active;Releasing
type ReservationState string

const (
	// ReservationReserved: approved, but no pod of the release exists yet
	// (unclaimed). It lapses at ExpiresAt.
	ReservationReserved ReservationState = "Reserved"
	// ReservationActive: pods of the release were observed (claimed). It never
	// lapses by time; it is released only after cleanup is verified.
	ReservationActive ReservationState = "Active"
	// ReservationReleasing: the owner ended (terminal phase, deleted, policy
	// deleted). The entry still counts against capacity until no pod of the
	// release remains, then it is removed.
	ReservationReleasing ReservationState = "Releasing"
)

// ReservationOwner identifies the ReleaseRequest that owns a reservation.
type ReservationOwner struct {
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`
	// +kubebuilder:validation:MaxLength=253
	Name string    `json:"name"`
	UID  types.UID `json:"uid"`
}

// ReservedWorkload identifies a workload of a reservation.
type ReservedWorkload struct {
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
	// +optional
	UID types.UID `json:"uid,omitempty"`
}

// ReservedPodScope holds the pod attributes that quota scopes select on.
type ReservedPodScope struct {
	// +kubebuilder:validation:MaxLength=253
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
	// +optional
	BestEffort bool `json:"bestEffort,omitempty"`
	// +optional
	Terminating bool `json:"terminating,omitempty"`
	// +optional
	CrossNamespaceAffinity bool `json:"crossNamespaceAffinity,omitempty"`
}

// ReservationEvidence records the capacity decision behind a reservation.
type ReservationEvidence struct {
	Decision Decision `json:"decision"`
	// +kubebuilder:validation:MaxLength=64
	ReasonCode string `json:"reasonCode"`
	// +optional
	Limiting *ConstraintReference `json:"limiting,omitempty"`
	// LimitingRemaining is the capacity left on the limiting constraint after
	// this release.
	// +optional
	LimitingRemaining *resource.Quantity `json:"limitingRemaining,omitempty"`
	EvaluatedAt       metav1.Time        `json:"evaluatedAt"`
	// StorageDecision is the storage preflight outcome the reservation was
	// granted with (architecture §5.10).
	// +optional
	StorageDecision StorageDecision `json:"storageDecision,omitempty"`
	// StorageDigest binds the reservation to the storage facts it was
	// evaluated on (claims, bound volumes, access and volume modes, read-only
	// mounts). A change produces a new digest and a new evaluation.
	// +kubebuilder:validation:MaxLength=80
	// +optional
	StorageDigest string `json:"storageDigest,omitempty"`
}

// LedgerReservation is one entry of the authoritative reservation ledger (D12).
// It is logical bookkeeping between CapacityOps-managed releases: it does NOT
// hold Kubernetes quota, and unmanaged workloads can still consume the capacity
// it accounts for.
type LedgerReservation struct {
	// ID is "rr-<request UID>". A request UID is never reused, so a recreated
	// request with the same name gets a new entry.
	// +kubebuilder:validation:MaxLength=80
	ID      string           `json:"id"`
	Request ReservationOwner `json:"request"`
	// PolicyUID and PolicyGeneration identify the policy version the decision used.
	PolicyUID        types.UID        `json:"policyUID"`
	PolicyGeneration int64            `json:"policyGeneration"`
	Target           ReservedWorkload `json:"target"`
	// +optional
	Baseline *ReservedWorkload `json:"baseline,omitempty"`
	Strategy ReleaseStrategy   `json:"strategy"`
	Identity ReleaseIdentity   `json:"identity"`
	// Domains are the stable IDs of the constraint domains (quotas) the release
	// was evaluated against. Evidence only: pods are charged to every domain
	// covering their namespace, so accounting matches by namespace and scope.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Domains []string `json:"domains,omitempty"`
	// +optional
	PodScope *ReservedPodScope `json:"podScope,omitempty"`
	// PodCharge is the quota charge of one new-template pod.
	// +optional
	PodCharge corev1.ResourceList `json:"podCharge,omitempty"`
	// Peak is the reserved peak over all reserved rollout stages.
	// +optional
	Peak corev1.ResourceList `json:"peak,omitempty"`
	// AttributablePods caps how many of the target's pods of this revision
	// offset Peak: the pods the plan creates on the target (BlueGreen: Green's
	// planned replicas; RollingUpdate: the replaced production pods). Pods
	// beyond it are unplanned growth: in quota usage, not covered by the plan.
	// +kubebuilder:validation:Minimum=0
	// +optional
	AttributablePods int32 `json:"attributablePods,omitempty"`
	// AttributablePromotedPods caps how many new-template production pods
	// offset Peak during a BlueGreen promotion (N_p + h). It is set only for
	// releases whose lifecycle CapacityOps follows (Flagger), where the
	// promoted pods can be identified; otherwise promoted pods stay reserved
	// until the release ends (R18).
	// +kubebuilder:validation:Minimum=0
	// +optional
	AttributablePromotedPods int32 `json:"attributablePromotedPods,omitempty"`
	// Outstanding is Peak minus the charge of the release's own pods that
	// already exist (and are therefore in quota usage), floored at zero. Other
	// releases' evaluations count Outstanding, never Peak.
	// +optional
	Outstanding corev1.ResourceList `json:"outstanding,omitempty"`
	State       ReservationState    `json:"state"`
	CreatedAt   metav1.Time         `json:"createdAt"`
	// ExpiresAt applies only to Reserved (unclaimed) entries.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
	// +optional
	ClaimedAt *metav1.Time `json:"claimedAt,omitempty"`
	// +optional
	ReleasingSince *metav1.Time `json:"releasingSince,omitempty"`
	// +kubebuilder:validation:MaxLength=64
	// +optional
	ReleaseReason string              `json:"releaseReason,omitempty"`
	Evidence      ReservationEvidence `json:"evidence"`
}

// CapacityPolicyStatus defines the observed state of CapacityPolicy.
type CapacityPolicyStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// MatchedNamespaces is the number of namespaces currently selected.
	// +optional
	MatchedNamespaces int32 `json:"matchedNamespaces,omitempty"`
	// ConflictingNamespaces lists (up to 16) selected namespaces that another
	// policy also selects. No reservation is made in them (D15).
	// +kubebuilder:validation:MaxItems=16
	// +optional
	ConflictingNamespaces []string `json:"conflictingNamespaces,omitempty"`
	// ReservationCount is the number of ledger entries.
	// +optional
	ReservationCount int32 `json:"reservationCount,omitempty"`
	// Reservations is the authoritative reservation ledger (D12). Only
	// CapacityOps writes it, always with a compare-and-swap on the policy's
	// resourceVersion. A ReleaseRequest is authorized only by a matching entry here.
	// +listType=map
	// +listMapKey=id
	// +kubebuilder:validation:MaxItems=256
	// +optional
	Reservations []LedgerReservation `json:"reservations,omitempty"`
	// BreakGlass is the observed state of each break-glass grant.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +optional
	BreakGlass []BreakGlassStatus `json:"breakGlass,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=cpol
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Namespaces",type=integer,JSONPath=`.status.matchedNamespaces`
// +kubebuilder:printcolumn:name="MaxConcurrent",type=integer,JSONPath=`.spec.maxConcurrentRollouts`
// +kubebuilder:printcolumn:name="Reservations",type=integer,JSONPath=`.status.reservationCount`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// CapacityPolicy is the Schema for the capacitypolicies API.
type CapacityPolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`
	// +required
	Spec CapacityPolicySpec `json:"spec"`
	// +optional
	Status CapacityPolicyStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// CapacityPolicyList contains a list of CapacityPolicy.
type CapacityPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []CapacityPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &CapacityPolicy{}, &CapacityPolicyList{})
		return nil
	})
}
