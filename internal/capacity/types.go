/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Decision is the outcome of an evaluation. The values match the API enum.
type Decision string

// Decisions.
const (
	DecisionFits         Decision = "Fits"
	DecisionInsufficient Decision = "Insufficient"
	DecisionUnknown      Decision = "Unknown"
	DecisionUnsupported  Decision = "Unsupported"
)

// ReasonCode is a stable, machine-readable reason for a decision.
type ReasonCode string

// Reason codes. Metric labels may use these (bounded set).
const (
	ReasonCapacityAvailable    ReasonCode = "CapacityAvailable"
	ReasonNoConstraints        ReasonCode = "NoQuota"
	ReasonInsufficientQuota    ReasonCode = "InsufficientQuota"
	ReasonQuotaStatusUnknown   ReasonCode = "QuotaStatusUnknown"
	ReasonUnsupported          ReasonCode = "UnsupportedConstraint"
	ReasonAdmissionWouldReject ReasonCode = "AdmissionWouldReject"
	ReasonInvalidInput         ReasonCode = "InvalidInput"
)

// FindingKind classifies a finding. The values match the API enum.
type FindingKind string

// Finding kinds.
const (
	FindingInvalid     FindingKind = "Invalid"
	FindingUnsupported FindingKind = "Unsupported"
	FindingAssumption  FindingKind = "Assumption"
	FindingInfo        FindingKind = "Info"
)

// Finding is an assumption, limitation or problem behind a decision.
type Finding struct {
	Kind    FindingKind
	Code    string
	Message string
}

// ProtectionMode selects production HPA protection (D14).
type ProtectionMode string

// Protection modes.
const (
	ProtectionNone          ProtectionMode = "None"
	ProtectionNextScaleUp   ProtectionMode = "NextScaleUp"
	ProtectionMaxReplicas   ProtectionMode = "MaxReplicas"
	ProtectionFixedReplicas ProtectionMode = "FixedReplicas"
	ProtectionPercentage    ProtectionMode = "Percentage"
)

// Protection is the production HPA protection policy.
type Protection struct {
	Mode       ProtectionMode
	Replicas   int32 // FixedReplicas
	Percentage int32 // Percentage
}

// Policy is the normalized subset of a CapacityPolicy the engine needs.
type Policy struct {
	CPU              bool
	Memory           bool
	EphemeralStorage bool
	Pods             bool
	Limits           bool
	Protection       Protection
	// ReservePromotion makes promotion, rollback and cleanup demand part of the
	// approval. When false, only the candidate stages are checked.
	ReservePromotion bool
}

// DefaultPolicy returns the CRD defaults.
func DefaultPolicy() Policy {
	return Policy{CPU: true, Memory: true, EphemeralStorage: true, Pods: true, Limits: true,
		Protection: Protection{Mode: ProtectionNextScaleUp}, ReservePromotion: true}
}

// Strategy is the release strategy.
type Strategy string

// Strategies.
const (
	// StrategyBlueGreen: a separate candidate (Green) workload runs next to
	// production, then production is rolled to the new template (Flagger
	// kubernetes provider).
	StrategyBlueGreen Strategy = "BlueGreen"
	// StrategyRollingUpdate: one Deployment rolls from the old to the new template.
	StrategyRollingUpdate Strategy = "RollingUpdate"
)

// TrackedConfig is configuration that is part of the release identity
// (for example a ConfigMap tracked by Flagger). Digest is a hash of its content.
type TrackedConfig struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Digest string `json:"digest"`
}

// WorkloadSpec is the canonical specification of the release: what the
// identity hashes.
type WorkloadSpec struct {
	Template corev1.PodTemplateSpec
	Strategy appsv1.DeploymentStrategy
	// ReplicasSet records whether the target sets spec.replicas: it changes how
	// many Green pods start and can bypass the gate (E8d).
	ReplicasSet    bool
	TrackedConfigs []TrackedConfig
}

// HPA is the normalized part of a HorizontalPodAutoscaler.
type HPA struct {
	Name        string
	MinReplicas int32
	MaxReplicas int32
	// BehaviorSet is true when spec.behavior is set. Without it the controller
	// uses its legacy rate limit, max(2 x current, 4).
	BehaviorSet bool
	// ScaleUp is spec.behavior.scaleUp; nil fields take the API defaults.
	ScaleUp *autoscalingv2.HPAScalingRules
}

// Release is the release under evaluation.
type Release struct {
	Namespace string
	// Name identifies the release in messages (e.g. the ReleaseRequest name).
	Name     string
	Strategy Strategy
	// Workload is the NEW specification (the target Deployment).
	Workload WorkloadSpec
	// CandidateReplicas is how many Green pods the deployment tool starts with
	// (BlueGreen). Use FlaggerStartReplicas for Flagger.
	CandidateReplicas int32
	// CandidateHPA is the HPA that may grow Green during analysis. Its growth is
	// not reserved; it is reported as an assumption.
	CandidateHPA *HPA
	// Baseline is the production pod template (Flagger: the primary). Required
	// for BlueGreen; for RollingUpdate, the Deployment's current template.
	Baseline *corev1.PodTemplateSpec
	// BaselineName names the production workload (used to skip it in Protected).
	BaselineName string
	// BaselineReplicas is the live production replica count (N_p).
	BaselineReplicas int32
	// BaselineHPA protects production growth during the release.
	BaselineHPA *HPA
	// ExistingCandidatePods and ExistingPromotedPods count pods of the new
	// template that already exist and are charged (not terminating). They are
	// already in quota usage, so they reduce the outstanding demand.
	ExistingCandidatePods int32
	ExistingPromotedPods  int32
}

// ProtectedWorkload is a production workload whose HPA growth is protected.
type ProtectedWorkload struct {
	Name            string
	Namespace       string
	Template        corev1.PodTemplateSpec
	CurrentReplicas int32
	HPA             *HPA
}

// Constraint is a platform-neutral capacity constraint (quota domain).
type Constraint struct {
	// Kind is the source type, e.g. "ResourceQuota" (or, later, "ClusterResourceQuota").
	Kind string
	// Namespace is set for namespaced sources; Name is the object name.
	Namespace string
	Name      string
	// Namespaces are the namespaces whose pods are charged to this domain.
	Namespaces []string
	// Hard is the limit admission enforces; Used is the current charge.
	Hard corev1.ResourceList
	Used corev1.ResourceList
	// Unsynced lists limits in spec.hard that the quota controller has not yet
	// copied to status.hard. Admission does not enforce them until it does, and
	// their usage is unknown, so the engine reports Unknown (fail closed).
	Unsynced      []corev1.ResourceName
	Scopes        []corev1.ResourceQuotaScope
	ScopeSelector *corev1.ScopeSelector
}

// ID is a stable identifier, e.g. "ResourceQuota/team-a/compute".
func (c Constraint) ID() string {
	return c.Kind + "/" + c.Namespace + "/" + c.Name
}

// PodScope holds the pod attributes that quota scopes select on.
type PodScope struct {
	PriorityClassName      string `json:"priorityClassName,omitempty"`
	BestEffort             bool   `json:"bestEffort,omitempty"`
	Terminating            bool   `json:"terminating,omitempty"`
	CrossNamespaceAffinity bool   `json:"crossNamespaceAffinity,omitempty"`
}

// Reservation is another release's outstanding reservation (from the ledger).
type Reservation struct {
	Owner     string
	Namespace string
	// Outstanding is in quota resource names (e.g. requests.cpu, pods).
	Outstanding corev1.ResourceList
	// Scope of the reserved pods. Nil means unknown: the reservation then counts
	// against every domain covering its namespace (counting twice is safe,
	// never counting is not).
	Scope *PodScope
}

// Input is a complete, normalized snapshot.
type Input struct {
	// Now is the evaluation time (used only for terminating-pod accounting helpers
	// and recorded nowhere else). The engine never reads the clock.
	Now     time.Time
	Policy  Policy
	Release Release
	// Constraints may include domains that do not cover the release namespace;
	// they are ignored.
	Constraints []Constraint
	// LimitRanges by namespace, as read from the API (any order).
	LimitRanges map[string][]corev1.LimitRange
	// RuntimeClasses maps a RuntimeClass name to its pod overhead (nil when the
	// class defines none). A missing class means admission would reject the pod.
	RuntimeClasses map[string]corev1.ResourceList
	Protected      []ProtectedWorkload
	Reservations   []Reservation
}

// ConstraintStatus is how one constraint resource was treated.
type ConstraintStatus string

// Constraint statuses (match the API enum).
const (
	StatusEvaluated       ConstraintStatus = "Evaluated"
	StatusNotAffected     ConstraintStatus = "NotAffected"
	StatusSkippedByPolicy ConstraintStatus = "SkippedByPolicy"
	StatusUnsupported     ConstraintStatus = "Unsupported"
	StatusUnknown         ConstraintStatus = "Unknown"
)

// ConstraintResult is the result for one constraint and resource. For
// Evaluated entries Remaining = Hard - Used - Reserved - Headroom - Required.
type ConstraintResult struct {
	Domain    string
	Resource  corev1.ResourceName
	Status    ConstraintStatus
	Hard      resource.Quantity
	Used      resource.Quantity
	Reserved  resource.Quantity
	Headroom  resource.Quantity
	Required  resource.Quantity
	Remaining resource.Quantity
	Fits      bool
	Message   string
}

// ConstraintRef names one constraint resource.
type ConstraintRef struct {
	Domain   string
	Resource corev1.ResourceName
}

// StageName names a rollout stage.
type StageName string

// Stages.
const (
	StageCandidate  StageName = "Candidate"
	StageValidation StageName = "Validation"
	StagePromotion  StageName = "Promotion"
	StageRollback   StageName = "Rollback"
	StageCleanup    StageName = "Cleanup"
)

// Stage is the additional quota charge of a rollout stage over the usage
// before the release started.
type Stage struct {
	Name        StageName
	Additional  corev1.ResourceList
	Reserved    bool
	Description string
}

// HeadroomEntry explains the protection computed for one workload.
type HeadroomEntry struct {
	Workload string
	HPA      string
	Mode     ProtectionMode
	Pods     int32
	PerPod   corev1.ResourceList
	Note     string
}

// Identity is the deterministic release identity (D20).
type Identity struct {
	Revision     string
	DemandDigest string
}

// Result is the structured outcome. All slices are deterministically ordered.
type Result struct {
	Decision Decision
	Reason   ReasonCode
	Message  string
	Identity Identity

	CandidateReplicas int32
	// CandidatePod is the quota charge of one new-template pod.
	CandidatePod corev1.ResourceList
	// CandidateScope is the scope attributes of new-template pods.
	CandidateScope PodScope
	Stages         []Stage
	// Required is the outstanding peak over reserved stages.
	Required corev1.ResourceList
	// AttributableCandidatePods and AttributablePromotedPods cap how many
	// existing pods of the release offset the peak (see AttributablePods).
	AttributableCandidatePods int32
	AttributablePromotedPods  int32
	// ProtectedHeadroom is the largest protected headroom per resource over all
	// evaluated domains.
	ProtectedHeadroom corev1.ResourceList
	Headroom          []HeadroomEntry
	// Available is the smallest remaining capacity per resource before this
	// release, over all evaluated domains.
	Available   corev1.ResourceList
	Constraints []ConstraintResult
	Limiting    *ConstraintRef
	Findings    []Finding
}
