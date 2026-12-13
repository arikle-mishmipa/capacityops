/*
Copyright 2026 arikle-mishmipa.
*/

// Package reservation implements the authoritative reservation ledger (D12):
// fresh snapshot reads, compare-and-swap writes on CapacityPolicy.status, and the
// pure rules that decide when a reservation authorizes a release, is claimed by
// a rollout, and may be released. The ledger is logical bookkeeping between
// CapacityOps-managed releases; it never holds Kubernetes quota.
package reservation

import (
	"cmp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
)

// EntryID is the ledger key of a request. Request UIDs are never reused, so a
// request recreated under the same name never inherits an old reservation.
func EntryID(uid types.UID) string { return "rr-" + string(uid) }

// Located is a ledger entry together with the policy that holds it.
type Located struct {
	Policy *capacityv1alpha1.CapacityPolicy
	Entry  *capacityv1alpha1.LedgerReservation
}

// FindEntry looks for the entry of request uid in every policy's ledger. An
// entry can sit in a policy that no longer governs the namespace (binding
// changed), so all ledgers are searched.
func FindEntry(policies []capacityv1alpha1.CapacityPolicy, uid types.UID) *Located {
	id := EntryID(uid)
	for i := range policies {
		for j := range policies[i].Status.Reservations {
			if policies[i].Status.Reservations[j].ID == id {
				return &Located{Policy: &policies[i], Entry: &policies[i].Status.Reservations[j]}
			}
		}
	}
	return nil
}

// EngineReservations converts every ledger entry of every policy, except the
// one owned by exclude, into engine reservations. Entries of all policies count,
// whichever policy governs the namespace now: pods are charged by namespace, so
// an entry left in a previously governing policy still describes real demand.
// Releasing entries count too, until cleanup is verified.
func EngineReservations(policies []capacityv1alpha1.CapacityPolicy, exclude types.UID) []capacity.Reservation {
	var out []capacity.Reservation
	for i := range policies {
		for _, e := range policies[i].Status.Reservations {
			if e.Request.UID == exclude {
				continue
			}
			r := capacity.Reservation{Owner: e.ID, Namespace: e.Request.Namespace, Outstanding: e.Outstanding.DeepCopy()}
			if e.PodScope != nil {
				r.Scope = &capacity.PodScope{PriorityClassName: e.PodScope.PriorityClassName,
					BestEffort: e.PodScope.BestEffort, Terminating: e.PodScope.Terminating,
					CrossNamespaceAffinity: e.PodScope.CrossNamespaceAffinity}
			}
			out = append(out, r)
		}
	}
	return out
}

// ActiveInNamespace counts entries that hold a rollout slot in namespace ns
// (Reserved or Active), in any policy, except the one owned by exclude.
func ActiveInNamespace(policies []capacityv1alpha1.CapacityPolicy, ns string, exclude types.UID) int {
	n := 0
	for i := range policies {
		for _, e := range policies[i].Status.Reservations {
			if e.Request.Namespace == ns && e.Request.UID != exclude &&
				(e.State == capacityv1alpha1.ReservationReserved || e.State == capacityv1alpha1.ReservationActive) {
				n++
			}
		}
	}
	return n
}

// Authorization is the answer to "may this release proceed now?".
type Authorization struct {
	Allowed bool
	Reason  string
}

// Authorize decides whether the ledger authorizes request rr. It is the only
// authorization rule: ReleaseRequest status never authorizes anything by itself.
// All of these must hold:
//   - the governing policy (exactly one) holds an entry for the request UID;
//   - the entry is Active, or Reserved and not expired at now;
//   - the entry was written for the policy's current generation;
//   - the entry's revision equals the live target's revision (no stale approval
//     for a newer revision).
func Authorize(governing *capacityv1alpha1.CapacityPolicy, policies []capacityv1alpha1.CapacityPolicy,
	rrUID types.UID, liveRevision string, now time.Time) Authorization {
	loc := FindEntry(policies, rrUID)
	switch {
	case governing == nil:
		return Authorization{Reason: "no single CapacityPolicy governs the namespace"}
	case loc == nil:
		return Authorization{Reason: "the ledger holds no reservation for this request"}
	case loc.Policy.UID != governing.UID || loc.Entry.PolicyUID != governing.UID:
		return Authorization{Reason: "the reservation is held by a policy that does not govern the namespace"}
	case loc.Entry.PolicyGeneration != governing.Generation:
		return Authorization{Reason: "the policy changed since the reservation was made; it must be revalidated"}
	case liveRevision == "" || loc.Entry.Identity.Revision != liveRevision:
		return Authorization{Reason: "the reservation is for a different revision than the live target"}
	}
	switch loc.Entry.State {
	case capacityv1alpha1.ReservationActive:
		return Authorization{Allowed: true, Reason: "active reservation"}
	case capacityv1alpha1.ReservationReserved:
		if loc.Entry.ExpiresAt != nil && !now.Before(loc.Entry.ExpiresAt.Time) {
			return Authorization{Reason: "the reservation expired"}
		}
		return Authorization{Allowed: true, Reason: "reserved"}
	default:
		return Authorization{Reason: "the reservation is being released"}
	}
}

// WorkloadObservation is what CapacityOps observed about one workload of a
// release, from fresh reads. Pod counts follow quota accounting: "charged"
// mirrors the quota evaluator (terminating pods stay charged), "consumed"
// excludes terminating pods.
type WorkloadObservation struct {
	Name  string
	Found bool
	// SpecReplicas is spec.replicas (defaulted to 1 when unset).
	SpecReplicas       int32
	Generation         int64
	ObservedGeneration int64
	StatusReplicas     int32
	UpdatedReplicas    int32
	AvailableReplicas  int32
	// RunsRevision is true when the workload's current template has the
	// reservation's revision identity.
	RunsRevision bool
	// RevisionPodsCharged and RevisionPodsConsumed count pods of the revision.
	// When the workload is gone, every remaining pod it owned is counted here
	// (its revision can no longer be computed; conservative).
	RevisionPodsCharged  int32
	RevisionPodsConsumed int32
	// OtherPodsCharged counts charged pods of the workload's other templates.
	OtherPodsCharged int32
	// PromotedPodsConsumed counts the consumed revision pods of ReplicaSets
	// created since the release was claimed (baseline of a lifecycle-followed
	// BlueGreen release only): the promoted new-template production pods.
	PromotedPodsConsumed int32
}

// Quiescent reports that a workload has finished rolling: the controller saw
// the latest generation, all replicas are updated and available, and no pod of
// another template is still charged. A workload that is gone is quiescent once
// none of its pods remain charged.
func (w WorkloadObservation) Quiescent() bool {
	if !w.Found {
		return w.RevisionPodsCharged == 0 && w.OtherPodsCharged == 0
	}
	return w.ObservedGeneration >= w.Generation && w.StatusReplicas == w.SpecReplicas &&
		w.UpdatedReplicas == w.SpecReplicas && w.AvailableReplicas == w.SpecReplicas && w.OtherPodsCharged == 0
}

// Observation is the observed state of a release's workloads.
type Observation struct {
	Target   WorkloadObservation
	Baseline *WorkloadObservation
}

// RolloutStarted reports that pods of the reserved revision exist: the
// reservation is claimed by real work and must no longer lapse by time.
func RolloutStarted(o Observation) bool { return o.Target.RevisionPodsCharged > 0 }

// RolloutFinished reports that a claimed direct release has come to rest
// (Phase C rule for direct requests; Phase D replaces it with the deployment
// tool's own lifecycle):
//   - RollingUpdate: the target runs the revision, every replica is updated and
//     available, and no pod of the old template is still charged;
//   - BlueGreen: Green is scaled to zero with no pod left, and the baseline is
//     quiescent. Promotion and rollback look the same here; only a lifecycle
//     integration (Phase D) can tell them apart.
func RolloutFinished(strategy capacityv1alpha1.ReleaseStrategy, o Observation) bool {
	if strategy == capacityv1alpha1.StrategyRollingUpdate {
		return o.Target.Found && o.Target.RunsRevision && o.Target.Quiescent() &&
			o.Target.RevisionPodsConsumed == o.Target.SpecReplicas
	}
	green := o.Target.RevisionPodsCharged == 0 && (!o.Target.Found || o.Target.SpecReplicas == 0)
	return green && (o.Baseline == nil || o.Baseline.Quiescent())
}

// ReleaseSafe reports whether an entry may be removed from the ledger, with
// the reason when it may not. It never relies on the request's phase (R2: a
// failed promotion leaves Green running), only on observed pods:
//   - an unclaimed entry whose revision has no pod is safe at once;
//   - otherwise the release must be at rest (RolloutFinished), or its revision
//     must no longer run anywhere: no pod of it charged and the target no
//     longer rolling towards it.
func ReleaseSafe(e *capacityv1alpha1.LedgerReservation, o Observation) (bool, string) {
	if e.ClaimedAt == nil && o.Target.RevisionPodsCharged == 0 {
		return true, "no pod of the release was created"
	}
	if RolloutFinished(e.Strategy, o) {
		return true, "the release's workloads are at rest"
	}
	abandoned := o.Target.RevisionPodsCharged == 0 &&
		(!o.Target.Found || !o.Target.RunsRevision || o.Target.SpecReplicas == 0) &&
		(o.Baseline == nil || o.Baseline.Quiescent())
	if abandoned {
		return true, "no pod of the release remains and nothing rolls towards it"
	}
	return false, "pods of the release remain or a rollout is still in progress"
}

// RefreshOutstanding recomputes an entry's outstanding amount from the
// release's consumed pods: the target's pods of the revision, counting at most
// AttributablePods of them (unplanned growth does not cover the rest of the
// plan), and the promoted production pods, counting at most
// AttributablePromotedPods (zero unless the lifecycle is followed). It never
// exceeds the approved peak and never goes below zero.
func RefreshOutstanding(e *capacityv1alpha1.LedgerReservation, consumedPods, promotedPods int32) corev1.ResourceList {
	return capacity.Outstanding(e.Peak, e.PodCharge,
		min(consumedPods, e.AttributablePods)+min(promotedPods, e.AttributablePromotedPods))
}

// QueueKey orders waiting requests: FIFO by server-assigned creation time,
// then name, then UID (explicit, total tie-breaking; creation timestamps have
// one-second resolution).
type QueueKey struct {
	Created time.Time
	Name    string
	UID     types.UID
}

// CompareQueueKeys orders two queue keys.
func CompareQueueKeys(a, b QueueKey) int {
	if c := a.Created.Compare(b.Created); c != 0 {
		return c
	}
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	return cmp.Compare(a.UID, b.UID)
}

// KeyOf returns the queue key of a request.
func KeyOf(rr *capacityv1alpha1.ReleaseRequest) QueueKey {
	return QueueKey{Created: rr.CreationTimestamp.Time, Name: rr.Name, UID: rr.UID}
}

// Waiting reports whether a request is waiting for admission: not terminal,
// not cancelled, and without a ledger entry (in any policy). A request that is
// "Approved" in its status but has no entry is waiting too: status alone
// authorizes nothing.
func Waiting(rr *capacityv1alpha1.ReleaseRequest, policies []capacityv1alpha1.CapacityPolicy) bool {
	return rr.DeletionTimestamp == nil && !rr.Status.Phase.IsTerminal() && !rr.Spec.Cancel &&
		FindEntry(policies, rr.UID) == nil
}

// QueuePosition returns the 1-based position of rr among the waiting requests
// of its namespace (strict FIFO, no backfill), and the request at the head.
func QueuePosition(rr *capacityv1alpha1.ReleaseRequest, all []capacityv1alpha1.ReleaseRequest,
	policies []capacityv1alpha1.CapacityPolicy) (int32, string) {
	var waiting []*capacityv1alpha1.ReleaseRequest
	for i := range all {
		if all[i].Namespace == rr.Namespace && (all[i].UID == rr.UID || Waiting(&all[i], policies)) {
			waiting = append(waiting, &all[i])
		}
	}
	slices.SortFunc(waiting, func(a, b *capacityv1alpha1.ReleaseRequest) int {
		return CompareQueueKeys(KeyOf(a), KeyOf(b))
	})
	for i, w := range waiting {
		if w.UID == rr.UID {
			return int32(i + 1), waiting[0].Name
		}
	}
	return 0, ""
}
