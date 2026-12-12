/*
Copyright 2026 arikle-mishmipa.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
}

// CapacityPolicyStatus defines the observed state of CapacityPolicy.
type CapacityPolicyStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// MatchedNamespaces is the number of namespaces currently selected.
	// +optional
	MatchedNamespaces int32 `json:"matchedNamespaces,omitempty"`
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
