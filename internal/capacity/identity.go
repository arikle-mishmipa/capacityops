/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Labels and annotations that controllers add to pod templates and that do not
// change what runs.
var ignoredTemplateLabels = []string{appsv1.DefaultDeploymentUniqueLabelKey}

// RevisionIdentity hashes the canonical workload specification: the pod
// template, the rollout strategy, whether spec.replicas is set, and tracked
// configuration. It is deterministic: JSON encoding of Kubernetes types sorts
// map keys, and resource quantities encode in canonical form ("1000m" and "1"
// hash the same).
func RevisionIdentity(w WorkloadSpec) string {
	tmpl := w.Template.DeepCopy()
	for _, l := range ignoredTemplateLabels {
		delete(tmpl.Labels, l)
	}
	if len(tmpl.Labels) == 0 {
		tmpl.Labels = nil
	}
	tmpl.CreationTimestamp = metav1.Time{}
	configs := slices.Clone(w.TrackedConfigs)
	slices.SortFunc(configs, func(a, b TrackedConfig) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return digest(struct {
		Template       *corev1.PodTemplateSpec   `json:"template"`
		Strategy       appsv1.DeploymentStrategy `json:"strategy"`
		ReplicasSet    bool                      `json:"replicasSet"`
		TrackedConfigs []TrackedConfig           `json:"trackedConfigs,omitempty"`
	}{tmpl, w.Strategy, w.ReplicasSet, configs})
}

// demandDigest hashes everything that sizes the release's demand: per-pod
// charges, scopes and replica counts.
func demandDigest(candidate, baseline corev1.ResourceList, scope PodScope, candidateReplicas,
	baselineReplicas int32, strategy Strategy) string {
	return digest(struct {
		Strategy          Strategy            `json:"strategy"`
		Candidate         corev1.ResourceList `json:"candidatePod"`
		Baseline          corev1.ResourceList `json:"baselinePod,omitempty"`
		Scope             PodScope            `json:"scope"`
		CandidateReplicas int32               `json:"candidateReplicas"`
		BaselineReplicas  int32               `json:"baselineReplicas"`
	}{strategy, candidate, baseline, scope, candidateReplicas, baselineReplicas})
}

func digest(v any) string {
	b, err := json.Marshal(v)
	if err != nil { // cannot happen for these types; fail visibly, never silently
		panic("capacity: cannot encode identity: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
