/*
Copyright 2026 arikle-mishmipa.
*/

package reservation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
)

// ErrTargetNotFound means the release's target (or its baseline) does not exist.
var ErrTargetNotFound = errors.New("workload not found")

// ErrTargetMismatch means spec.target.uid does not match the live target.
var ErrTargetMismatch = errors.New("target UID does not match")

// Snapshot is a fresh, normalized view of a release and its namespace, ready
// for the engine.
type Snapshot struct {
	Input    capacity.Input
	Target   *appsv1.Deployment
	Baseline *appsv1.Deployment
	// Revision is the live target's release identity (D20).
	Revision string
	Obs      Observation
}

// LoadSnapshot reads everything the engine needs with fresh reads: the target
// and baseline Deployments, their ReplicaSets and pods, the namespace's quotas,
// LimitRanges, HPAs and Deployments, and RuntimeClasses. Pods are listed before
// quotas are read (R3): a pod created in between is then counted in usage and
// still reserved (twice), never zero times. reservations are the other
// releases' outstanding ledger entries.
//
// promotedSince is set when CapacityOps follows the release's lifecycle
// (Flagger) and its entry is claimed: production pods of a ReplicaSet created
// at or after it are the promoted new-template pods (Flagger stamps a fresh
// flagger-id on every promotion, so a promotion always creates a new primary
// ReplicaSet). They are already in quota usage and offset the reservation (R18).
func LoadSnapshot(ctx context.Context, r client.Reader, rr *capacityv1alpha1.ReleaseRequest,
	policy *capacityv1alpha1.CapacityPolicySpec, reservations []capacity.Reservation, now time.Time,
	promotedSince *time.Time) (*Snapshot, error) {
	ns := rr.Namespace
	var deps appsv1.DeploymentList
	if err := r.List(ctx, &deps, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list Deployments: %w", err)
	}
	find := func(name string) *appsv1.Deployment {
		for i := range deps.Items {
			if deps.Items[i].Name == name {
				return &deps.Items[i]
			}
		}
		return nil
	}
	s := &Snapshot{Target: find(rr.Spec.Target.Name)}
	if s.Target == nil {
		return nil, fmt.Errorf("target Deployment %s/%s: %w", ns, rr.Spec.Target.Name, ErrTargetNotFound)
	}
	if rr.Spec.Target.UID != "" && rr.Spec.Target.UID != s.Target.UID {
		return nil, fmt.Errorf("target %s has UID %s, the request names %s: %w",
			s.Target.Name, s.Target.UID, rr.Spec.Target.UID, ErrTargetMismatch)
	}
	if rr.Spec.Baseline != nil {
		s.Baseline = find(rr.Spec.Baseline.Name)
		if s.Baseline == nil {
			return nil, fmt.Errorf("baseline Deployment %s/%s: %w", ns, rr.Spec.Baseline.Name, ErrTargetNotFound)
		}
		if rr.Spec.Baseline.UID != "" && rr.Spec.Baseline.UID != s.Baseline.UID {
			return nil, fmt.Errorf("baseline %s has UID %s, the request names %s: %w",
				s.Baseline.Name, s.Baseline.UID, rr.Spec.Baseline.UID, ErrTargetMismatch)
		}
	}
	strategy := strategyOf(rr)
	s.Revision = RevisionOf(s.Target)

	// Pods first (R3), then quotas.
	tw, oldTemplate, err := observeDeployment(ctx, r, s.Target, s.Revision, now, nil)
	if err != nil {
		return nil, err
	}
	s.Obs.Target = tw
	if s.Baseline != nil {
		bw, _, err := observeDeployment(ctx, r, s.Baseline, RevisionOf(s.Baseline), now, promotedSince)
		if err != nil {
			return nil, err
		}
		s.Obs.Baseline = &bw
	}

	var quotas corev1.ResourceQuotaList
	if err := r.List(ctx, &quotas, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list ResourceQuotas: %w", err)
	}
	var lrs corev1.LimitRangeList
	if err := r.List(ctx, &lrs, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list LimitRanges: %w", err)
	}
	var hpas autoscalingv2.HorizontalPodAutoscalerList
	if err := r.List(ctx, &hpas, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list HorizontalPodAutoscalers: %w", err)
	}
	var rcs nodev1.RuntimeClassList
	if err := r.List(ctx, &rcs); err != nil {
		return nil, fmt.Errorf("list RuntimeClasses: %w", err)
	}

	hpaFor := hpaIndex(hpas.Items)
	in := capacity.Input{
		Now:            now,
		Policy:         capacity.DefaultPolicy(),
		LimitRanges:    map[string][]corev1.LimitRange{ns: lrs.Items},
		RuntimeClasses: capacity.RuntimeClassOverheads(rcs.Items),
		Reservations:   reservations,
	}
	if policy != nil {
		in.Policy = capacity.PolicyFromSpec(*policy)
	}
	for i := range quotas.Items {
		in.Constraints = append(in.Constraints, capacity.FromResourceQuota(&quotas.Items[i]))
	}
	rel := capacity.Release{
		Namespace: ns, Name: rr.Name, Strategy: capacity.Strategy(strategy),
		Workload: workloadSpec(s.Target),
	}
	switch strategy {
	case capacityv1alpha1.StrategyRollingUpdate:
		rel.Baseline = oldTemplate
		rel.BaselineName = s.Target.Name
		rel.BaselineReplicas = replicasOf(s.Target)
		rel.BaselineHPA = capacity.FromHPA(hpaFor[s.Target.Name])
		rel.ExistingPromotedPods = tw.RevisionPodsConsumed
	default:
		rel.CandidateHPA = capacity.FromHPA(hpaFor[s.Target.Name])
		var primaryReplicas int32
		if s.Baseline != nil {
			rel.Baseline = s.Baseline.Spec.Template.DeepCopy()
			rel.BaselineName = s.Baseline.Name
			primaryReplicas = replicasOf(s.Baseline)
			rel.BaselineReplicas = primaryReplicas
			rel.BaselineHPA = capacity.FromHPA(hpaFor[s.Baseline.Name])
		}
		rel.CandidateReplicas = capacity.FlaggerStartReplicas(s.Target.Spec.Replicas, primaryReplicas, rel.CandidateHPA)
		if rr.Spec.Replicas != nil {
			rel.CandidateReplicas = *rr.Spec.Replicas
		}
		rel.ExistingCandidatePods = tw.RevisionPodsConsumed
		if s.Obs.Baseline != nil {
			rel.ExistingPromotedPods = s.Obs.Baseline.PromotedPodsConsumed
		}
	}
	in.Release = rel

	// Other HPA-managed Deployments in the namespace are protected production.
	for i := range deps.Items {
		d := &deps.Items[i]
		h := hpaFor[d.Name]
		if h == nil || d.Name == s.Target.Name || (s.Baseline != nil && d.Name == s.Baseline.Name) {
			continue
		}
		in.Protected = append(in.Protected, capacity.ProtectedWorkload{Name: d.Name, Namespace: ns,
			Template: *d.Spec.Template.DeepCopy(), CurrentReplicas: replicasOf(d), HPA: capacity.FromHPA(h)})
	}
	s.Input = in
	return s, nil
}

// Observe reads the observed state of a reservation's workloads without its
// request (the request may be gone). A workload whose UID differs from the
// recorded one is a different object and counts as gone.
func Observe(ctx context.Context, r client.Reader, e *capacityv1alpha1.LedgerReservation, now time.Time) (Observation, error) {
	ns := e.Request.Namespace
	var o Observation
	tw, err := observeRef(ctx, r, ns, e.Target, e.Identity.Revision, now)
	if err != nil {
		return o, err
	}
	o.Target = tw
	if e.Baseline != nil {
		bw, err := observeRef(ctx, r, ns, *e.Baseline, "", now)
		if err != nil {
			return o, err
		}
		o.Baseline = &bw
	}
	return o, nil
}

func observeRef(ctx context.Context, r client.Reader, ns string, ref capacityv1alpha1.ReservedWorkload,
	revision string, now time.Time) (WorkloadObservation, error) {
	var d appsv1.Deployment
	err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, &d)
	switch {
	case apierrors.IsNotFound(err) || (err == nil && ref.UID != "" && d.UID != ref.UID):
		w, err := observeOrphans(ctx, r, ns, ref, now)
		return w, err
	case err != nil:
		return WorkloadObservation{}, fmt.Errorf("read Deployment %s/%s: %w", ns, ref.Name, err)
	}
	if revision == "" { // baseline: its own current template
		revision = RevisionOf(&d)
	}
	w, _, err := observeDeployment(ctx, r, &d, revision, now, nil)
	return w, err
}

// observeOrphans counts the pods still owned (through ReplicaSets) by a
// Deployment that no longer exists. Garbage collection normally deletes them;
// until it has, they are charged and count as the release's pods.
func observeOrphans(ctx context.Context, r client.Reader, ns string, ref capacityv1alpha1.ReservedWorkload,
	now time.Time) (WorkloadObservation, error) {
	w := WorkloadObservation{Name: ref.Name}
	if ref.UID == "" {
		return w, nil
	}
	var rss appsv1.ReplicaSetList
	if err := r.List(ctx, &rss, client.InNamespace(ns)); err != nil {
		return w, fmt.Errorf("list ReplicaSets: %w", err)
	}
	owned := map[types.UID]bool{}
	for _, rs := range rss.Items {
		if ownedBy(rs.OwnerReferences, ref.UID) {
			owned[rs.UID] = true
		}
	}
	if len(owned) == 0 {
		return w, nil
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns)); err != nil {
		return w, fmt.Errorf("list Pods: %w", err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if ownerIn(p.OwnerReferences, owned) && capacity.PodCharged(p, now) {
			w.RevisionPodsCharged++
			if capacity.CountsAsConsumed(p, now) {
				w.RevisionPodsConsumed++
			}
		}
	}
	return w, nil
}

// observeDeployment counts the pods of d by template. It also returns the
// template of the largest ReplicaSet that is not the revision (the old
// template of a rolling update), if any.
func observeDeployment(ctx context.Context, r client.Reader, d *appsv1.Deployment, revision string,
	now time.Time, promotedSince *time.Time) (WorkloadObservation, *corev1.PodTemplateSpec, error) {
	w := WorkloadObservation{
		Name: d.Name, Found: true, SpecReplicas: replicasOf(d),
		Generation: d.Generation, ObservedGeneration: d.Status.ObservedGeneration,
		StatusReplicas: d.Status.Replicas, UpdatedReplicas: d.Status.UpdatedReplicas,
		AvailableReplicas: d.Status.AvailableReplicas,
		RunsRevision:      capacity.RevisionIdentity(workloadSpec(d)) == revision,
	}
	opts := []client.ListOption{client.InNamespace(d.Namespace)}
	if d.Spec.Selector != nil {
		sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector)
		if err != nil {
			return w, nil, fmt.Errorf("deployment %s selector: %w", d.Name, err)
		}
		opts = append(opts, client.MatchingLabelsSelector{Selector: sel})
	}
	var rss appsv1.ReplicaSetList
	if err := r.List(ctx, &rss, opts...); err != nil {
		return w, nil, fmt.Errorf("list ReplicaSets: %w", err)
	}
	isRevision := map[types.UID]bool{}
	promotedRS := map[types.UID]bool{}
	var old *appsv1.ReplicaSet
	for i := range rss.Items {
		rs := &rss.Items[i]
		if !ownedBy(rs.OwnerReferences, d.UID) {
			continue
		}
		spec := workloadSpec(d)
		spec.Template = rs.Spec.Template
		match := capacity.RevisionIdentity(spec) == revision
		isRevision[rs.UID] = match
		if match && promotedSince != nil &&
			!rs.CreationTimestamp.Time.Truncate(time.Second).Before(promotedSince.Truncate(time.Second)) {
			promotedRS[rs.UID] = true
		}
		if !match && (old == nil || rsReplicas(rs) > rsReplicas(old) ||
			(rsReplicas(rs) == rsReplicas(old) && strings.Compare(rs.Name, old.Name) < 0)) {
			old = rs
		}
	}
	var pods corev1.PodList
	if err := r.List(ctx, &pods, opts...); err != nil {
		return w, nil, fmt.Errorf("list Pods: %w", err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		rev, owned := ownerRevision(p.OwnerReferences, isRevision)
		if !owned || !capacity.PodCharged(p, now) {
			continue
		}
		if rev {
			w.RevisionPodsCharged++
			if capacity.CountsAsConsumed(p, now) {
				w.RevisionPodsConsumed++
				if ownerIn(p.OwnerReferences, promotedRS) {
					w.PromotedPodsConsumed++
				}
			}
		} else {
			w.OtherPodsCharged++
		}
	}
	if old == nil {
		return w, nil, nil
	}
	return w, old.Spec.Template.DeepCopy(), nil
}

// RevisionOf returns the release identity of a Deployment's current
// specification (D20).
func RevisionOf(d *appsv1.Deployment) string { return capacity.RevisionIdentity(workloadSpec(d)) }

func workloadSpec(d *appsv1.Deployment) capacity.WorkloadSpec {
	return capacity.WorkloadSpec{Template: *d.Spec.Template.DeepCopy(), Strategy: *d.Spec.Strategy.DeepCopy(),
		ReplicasSet: d.Spec.Replicas != nil}
}

func replicasOf(d *appsv1.Deployment) int32 {
	if d.Spec.Replicas == nil {
		return 1
	}
	return *d.Spec.Replicas
}

func rsReplicas(rs *appsv1.ReplicaSet) int32 {
	if rs.Spec.Replicas == nil {
		return 1
	}
	return max(*rs.Spec.Replicas, rs.Status.Replicas)
}

func ownedBy(refs []metav1.OwnerReference, uid types.UID) bool {
	return slices.ContainsFunc(refs, func(o metav1.OwnerReference) bool { return o.UID == uid })
}

func ownerIn(refs []metav1.OwnerReference, set map[types.UID]bool) bool {
	return slices.ContainsFunc(refs, func(o metav1.OwnerReference) bool { return set[o.UID] })
}

func ownerRevision(refs []metav1.OwnerReference, isRevision map[types.UID]bool) (revision, owned bool) {
	for _, o := range refs {
		if v, ok := isRevision[o.UID]; ok {
			return v, true
		}
	}
	return false, false
}

// hpaIndex maps a Deployment name to the HPA that scales it (the first by name
// when several do).
func hpaIndex(hpas []autoscalingv2.HorizontalPodAutoscaler) map[string]*autoscalingv2.HorizontalPodAutoscaler {
	slices.SortFunc(hpas, func(a, b autoscalingv2.HorizontalPodAutoscaler) int { return strings.Compare(a.Name, b.Name) })
	out := map[string]*autoscalingv2.HorizontalPodAutoscaler{}
	for i := range hpas {
		ref := hpas[i].Spec.ScaleTargetRef
		if ref.Kind != "Deployment" {
			continue
		}
		if _, ok := out[ref.Name]; !ok {
			out[ref.Name] = &hpas[i]
		}
	}
	return out
}

func strategyOf(rr *capacityv1alpha1.ReleaseRequest) capacityv1alpha1.ReleaseStrategy {
	if rr.Spec.Strategy == "" {
		return capacityv1alpha1.StrategyBlueGreen
	}
	return rr.Spec.Strategy
}
