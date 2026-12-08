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

// HPAHeadroomMode selects how much growth capacity is protected for production HPAs.
// +kubebuilder:validation:Enum=None;MaxReplicas;Percent
type HPAHeadroomMode string

const (
	// HPAHeadroomNone protects no HPA growth.
	HPAHeadroomNone HPAHeadroomMode = "None"
	// HPAHeadroomMaxReplicas protects growth from current replicas up to spec.maxReplicas.
	HPAHeadroomMaxReplicas HPAHeadroomMode = "MaxReplicas"
	// HPAHeadroomPercent protects growth of Percent% above current replicas, capped at maxReplicas.
	HPAHeadroomPercent HPAHeadroomMode = "Percent"
)

// ResourceValidation selects which quota dimensions are validated.
type ResourceValidation struct {
	// CPU validates requests.cpu / limits.cpu / cpu quotas.
	// +kubebuilder:default=true
	// +optional
	CPU *bool `json:"cpu,omitempty"`
	// Memory validates requests.memory / limits.memory / memory quotas.
	// +kubebuilder:default=true
	// +optional
	Memory *bool `json:"memory,omitempty"`
	// Pods validates the pods count quota.
	// +kubebuilder:default=true
	// +optional
	Pods *bool `json:"pods,omitempty"`
	// Limits also validates limits.* quotas (requests are always validated when enabled).
	// +kubebuilder:default=true
	// +optional
	Limits *bool `json:"limits,omitempty"`
}

// HPAHeadroomPolicy protects capacity that production workloads need to scale.
type HPAHeadroomPolicy struct {
	// +kubebuilder:default=MaxReplicas
	// +optional
	Mode HPAHeadroomMode `json:"mode,omitempty"`
	// Percent is used when Mode is Percent.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1000
	// +optional
	Percent *int32 `json:"percent,omitempty"`
}

// SurgeValidation controls validation of rolling-update surge during promotion.
type SurgeValidation struct {
	// Enabled includes the promotion rolling-update surge in peak demand.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// CapacityPolicySpec defines capacity governance for a set of namespaces.
type CapacityPolicySpec struct {
	// NamespaceSelector selects the namespaces this policy governs.
	// An empty selector matches all namespaces.
	NamespaceSelector metav1.LabelSelector `json:"namespaceSelector"`

	// Mode is audit (report only) or enforce (queue releases that do not fit).
	// +kubebuilder:default=audit
	// +optional
	Mode EnforcementMode `json:"mode,omitempty"`

	// Resources selects the quota dimensions to validate.
	// +kubebuilder:default={}
	// +optional
	Resources ResourceValidation `json:"resources,omitempty"`

	// HPAHeadroom protects production HPA scale-out capacity.
	// +kubebuilder:default={}
	// +optional
	HPAHeadroom HPAHeadroomPolicy `json:"hpaHeadroom,omitempty"`

	// Surge controls promotion surge validation.
	// +kubebuilder:default={}
	// +optional
	Surge SurgeValidation `json:"surge,omitempty"`

	// MaxConcurrentRollouts is the maximum number of approved or deploying
	// managed releases per namespace.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxConcurrentRollouts int32 `json:"maxConcurrentRollouts,omitempty"`

	// QueueTimeout is how long a release may stay Queued before it is marked Failed.
	// +kubebuilder:default="1h"
	// +optional
	QueueTimeout *metav1.Duration `json:"queueTimeout,omitempty"`

	// ApprovalTTL is how long an approval (and its logical reservation) stays
	// valid if the rollout does not start deploying.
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
