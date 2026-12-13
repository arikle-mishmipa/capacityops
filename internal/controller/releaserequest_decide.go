/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
	"github.com/arikle-mishmipa/capacityops/internal/storage"
)

const (
	evNormal  = corev1.EventTypeNormal
	evWarning = corev1.EventTypeWarning
)

// decision holds the fresh view of one attempt and builds the plan.
type decision struct {
	r       *ReleaseRequestReconciler
	ctx     context.Context
	now     time.Time
	rr      *capacityv1alpha1.ReleaseRequest
	binding reservation.Binding
	own     *reservation.Located
	p       *plan
	snap    *reservation.Snapshot
	result  *capacity.Result
	st      *storage.Result
	// v is the combined verdict of the capacity and storage checks; valid
	// once evaluated is true.
	v         verdict
	evaluated bool
	// canary is the release's Flagger Canary (Flagger requests only).
	canary *flagger.Canary
}

func (d *decision) metaNow() metav1.Time { return metav1.NewTime(d.now) }

func (d *decision) phase(to capacityv1alpha1.ReleasePhase, code, msg string) error {
	return setPhase(&d.p.status, d.rr.Status.Phase, to, code, msg, d.metaNow())
}

func (d *decision) cond(typ string, ok bool, reason, msg string) {
	setCondition(&d.p.status, d.rr.Generation, typ, ok, reason, msg)
}

// decide is the state machine. It returns the single ledger mutation of this
// attempt; the plan holds the desired request status.
func (d *decision) decide() (reservation.Mutation, error) {
	rr := d.rr
	if rr.Status.Phase.IsTerminal() {
		return d.terminal()
	}
	if rr.Spec.Cancel {
		if err := d.phase(capacityv1alpha1.PhaseCancelled, capacityv1alpha1.ReasonCancelled, "cancelled by spec.cancel"); err != nil {
			return reservation.Mutation{}, err
		}
		d.p.event(evNormal, capacityv1alpha1.ReasonCancelled, "release cancelled")
		return d.terminal()
	}

	gov := d.binding.Policy()
	var spec *capacityv1alpha1.CapacityPolicySpec
	if gov != nil {
		spec = &gov.Spec
	}
	var canaryErr error
	var since *time.Time
	if d.isFlagger() {
		d.canary, canaryErr = flagger.GetCanary(d.ctx, d.r.APIReader, rr.Namespace, rr.Spec.Flagger.CanaryName)
		if canaryErr != nil && !apierrors.IsNotFound(canaryErr) && !errors.Is(canaryErr, flagger.ErrNotInstalled) {
			return reservation.Mutation{}, fmt.Errorf("read Canary %s: %w", rr.Spec.Flagger.CanaryName, canaryErr)
		}
		if d.own != nil && d.own.Entry.ClaimedAt != nil {
			since = &d.own.Entry.ClaimedAt.Time
		}
	}
	snap, err := reservation.LoadSnapshot(d.ctx, d.r.APIReader, rr, spec,
		reservation.EngineReservations(d.binding.Policies, rr.UID), d.now, since)
	switch {
	case errors.Is(err, reservation.ErrTargetMismatch):
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonTargetMismatch, err.Error())
	case errors.Is(err, reservation.ErrTargetNotFound):
		return d.targetMissing(err)
	case err != nil:
		return reservation.Mutation{}, err
	}
	d.snap = snap

	// Identity (D20): a request is bound to one revision. A different live
	// revision supersedes it; it never carries an approval over.
	pinned := rr.Spec.ExpectedIdentity
	if pinned == "" && d.own != nil {
		pinned = d.own.Entry.Identity.Revision
	}
	if pinned == "" && rr.Status.Identity != nil {
		pinned = rr.Status.Identity.Revision
	}
	if pinned != "" && pinned != snap.Revision {
		return d.revisionChanged(pinned, snap.Revision)
	}

	if d.isFlagger() {
		switch {
		case apierrors.IsNotFound(canaryErr):
			d.p.event(evWarning, capacityv1alpha1.ReasonCanaryNotFound, "Canary %s no longer exists", rr.Spec.Flagger.CanaryName)
			return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryNotFound,
				"Canary "+rr.Spec.Flagger.CanaryName+" no longer exists")
		case canaryErr != nil && d.own == nil:
			return reservation.Mutation{}, d.wait(capacityv1alpha1.ReasonFlaggerNotInstalled, canaryErr.Error())
		}
	}

	if gov == nil {
		return d.ungoverned()
	}
	res := capacity.Evaluate(snap.Input)
	d.result = &res
	fillEvaluation(&d.p.status, &res)
	if err := d.checkStorage(); err != nil {
		return reservation.Mutation{}, err
	}
	d.v, d.evaluated = combine(&res, d.st), true
	d.p.status.Decision = d.v.decision
	d.p.status.Mode = gov.Spec.Mode
	d.p.status.Policy = gov.Name
	d.p.status.TargetUID = snap.Target.UID
	d.cond(capacityv1alpha1.ConditionCapacityAvailable, res.Decision == capacity.DecisionFits, string(res.Reason), res.Message)

	switch {
	case d.own != nil && d.own.Policy.UID == gov.UID:
		return d.holding(gov)
	case d.own != nil:
		return d.heldElsewhere()
	}
	return d.waiting(gov)
}

// revisionChanged ends a request whose target no longer runs its revision.
func (d *decision) revisionChanged(pinned, live string) (reservation.Mutation, error) {
	if to, code, msg, ok := d.promotedThenReplaced(live); ok {
		d.p.event(evNormal, code, "%s", msg)
		return d.finish(to, code, msg)
	}
	msg := fmt.Sprintf("the target's revision changed from %s to %s", pinned, live)
	if d.own != nil && d.own.Entry.State != capacityv1alpha1.ReservationReleasing {
		// The revision lock refuses this change unless a break-glass grant
		// covers the target (D37, D40): report which one.
		if g := activeGrant(d.binding.Policies, d.rr.Namespace, d.rr.Spec.Target.Name); g != nil {
			msg += fmt.Sprintf(" under break-glass grant %s (requested by %s: %q); the reservation stays counted until its pods are gone",
				g.Name, g.RequestedBy, g.Reason)
			d.p.event(evWarning, "BreakGlassUsed", "%s", msg)
		}
	}
	d.p.event(evNormal, capacityv1alpha1.ReasonSuperseded, "target now runs revision %s", live)
	return d.finish(capacityv1alpha1.PhaseSuperseded, capacityv1alpha1.ReasonSuperseded, truncate(msg, 1024))
}

// terminal releases the reservation of a finished request once that is safe.
func (d *decision) terminal() (reservation.Mutation, error) {
	if d.own == nil {
		mirrorReservation(&d.p.status, "", nil)
		d.cond(capacityv1alpha1.ConditionReserved, false, string(d.p.status.Phase), "no reservation is held")
		d.cond(capacityv1alpha1.ConditionReservationReleased, true, capacityv1alpha1.ReasonReservationReleased,
			"no reservation is held")
		d.cond(capacityv1alpha1.ConditionApproved, false, string(d.p.status.Phase), "the request is "+string(d.p.status.Phase))
		return reservation.Mutation{}, nil
	}
	e := d.own.Entry.DeepCopy()
	obs, err := reservation.Observe(d.ctx, d.r.APIReader, e, d.now)
	if err != nil {
		return reservation.Mutation{}, err
	}
	d.cond(capacityv1alpha1.ConditionApproved, false, string(d.p.status.Phase), "the request is "+string(d.p.status.Phase))
	d.cond(capacityv1alpha1.ConditionReserved, false, string(d.p.status.Phase), "the request ended; its reservation is being released")
	ok, why := reservation.ReleaseSafe(e, obs)
	if ok {
		mirrorReservation(&d.p.status, "", nil)
		d.cond(capacityv1alpha1.ConditionReservationReleased, true, capacityv1alpha1.ReasonReservationReleased, why)
		d.p.event(evNormal, "ReservationReleased", "reservation %s released from policy %s: %s", e.ID, d.own.Policy.Name, why)
		return reservation.Mutation{Op: reservation.OpRemove, Policy: d.own.Policy.Name, ID: e.ID}, nil
	}
	d.cond(capacityv1alpha1.ConditionReservationReleased, false, capacityv1alpha1.ReasonReleaseNotSafeYet, why)
	d.p.requeue = resyncReleasing
	if e.State == capacityv1alpha1.ReservationReleasing {
		mirrorReservation(&d.p.status, d.own.Policy.Name, e)
		return reservation.Mutation{}, nil
	}
	e.State = capacityv1alpha1.ReservationReleasing
	e.ReleasingSince = new(d.metaNow())
	e.ReleaseReason = string(d.p.status.Phase)
	e.ExpiresAt = nil
	mirrorReservation(&d.p.status, d.own.Policy.Name, e)
	return reservation.Mutation{Op: reservation.OpUpsert, Policy: d.own.Policy.Name, Entry: e}, nil
}

// finish moves the request to a terminal phase and releases its reservation.
func (d *decision) finish(to capacityv1alpha1.ReleasePhase, code, msg string) (reservation.Mutation, error) {
	if err := d.phase(to, code, msg); err != nil {
		return reservation.Mutation{}, err
	}
	return d.terminal()
}

// targetMissing: the target or baseline does not exist (any more).
func (d *decision) targetMissing(cause error) (reservation.Mutation, error) {
	if d.own != nil && d.own.Entry.State == capacityv1alpha1.ReservationActive {
		d.p.event(evWarning, capacityv1alpha1.ReasonTargetNotFound, "%s", cause.Error())
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonTargetNotFound, cause.Error())
	}
	d.p.status.Decision = capacityv1alpha1.DecisionUnknown
	d.cond(capacityv1alpha1.ConditionCapacityAvailable, false, capacityv1alpha1.ReasonTargetNotFound, cause.Error())
	var mut reservation.Mutation
	if d.own != nil { // an unclaimed reservation for a missing workload is revoked
		mut = reservation.Mutation{Op: reservation.OpRemove, Policy: d.own.Policy.Name, ID: d.own.Entry.ID}
		d.p.event(evWarning, capacityv1alpha1.ReasonApprovalRevoked, "approval revoked: %s", cause.Error())
	}
	return mut, d.wait(capacityv1alpha1.ReasonTargetNotFound, cause.Error())
}

// wait marks the request as waiting (Queued, or Requested before any queueing)
// without a reservation.
func (d *decision) wait(code, msg string) error {
	if err := d.phase(capacityv1alpha1.PhaseQueued, code, msg); err != nil {
		return err
	}
	mirrorReservation(&d.p.status, "", nil)
	d.cond(capacityv1alpha1.ConditionApproved, false, code, msg)
	d.cond(capacityv1alpha1.ConditionReserved, false, code, "no reservation is held")
	d.p.requeue = minDuration(d.p.requeue, resyncQueued)
	return nil
}

// ungoverned: no single policy governs the namespace.
func (d *decision) ungoverned() (reservation.Mutation, error) {
	code, msg := capacityv1alpha1.ReasonNoPolicy, "no CapacityPolicy governs namespace "+d.rr.Namespace
	if c := d.binding.Conflict(); c != "" {
		code, msg = capacityv1alpha1.ReasonPolicyConflict, c
		d.p.event(evWarning, code, "%s", c)
	}
	if d.own != nil {
		if d.inUse() {
			return d.keepActiveElsewhere(msg)
		}
		d.p.event(evWarning, capacityv1alpha1.ReasonBindingChanged, "approval withdrawn: %s", msg)
		return reservation.Mutation{Op: reservation.OpRemove, Policy: d.own.Policy.Name, ID: d.own.Entry.ID}, d.wait(code, msg)
	}
	if d.rr.Status.Phase == capacityv1alpha1.PhaseDeploying {
		// The rollout outlived its policy and the sweeper released the entry
		// once that was safe. A finished rollout completes; otherwise the
		// request waits, unauthorized, for a policy to govern it again.
		if reservation.RolloutFinished(strategyOf(d.rr), d.snap.Obs) {
			return d.finish(capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonRolloutQuiescent,
				"rollout finished after its policy stopped governing the namespace")
		}
		return reservation.Mutation{}, d.wait(code, msg)
	}
	if code == capacityv1alpha1.ReasonPolicyConflict {
		return reservation.Mutation{}, d.wait(code, msg)
	}
	if err := d.phase(capacityv1alpha1.PhaseRequested, code, msg); err != nil {
		return reservation.Mutation{}, err
	}
	d.cond(capacityv1alpha1.ConditionApproved, false, code, msg)
	return reservation.Mutation{}, nil
}

// heldElsewhere: the request's entry sits in a policy that no longer governs
// the namespace. An unclaimed entry is withdrawn (the next attempt re-admits
// under the governing policy); an active one stays where it is and keeps
// counting for everyone, because its pods exist.
func (d *decision) heldElsewhere() (reservation.Mutation, error) {
	if d.inUse() {
		return d.keepActiveElsewhere("policy " + d.own.Policy.Name + " no longer governs the namespace")
	}
	d.p.event(evWarning, capacityv1alpha1.ReasonBindingChanged, "approval withdrawn: policy %s no longer governs namespace %s",
		d.own.Policy.Name, d.rr.Namespace)
	d.p.requeue = time.Second
	mirrorReservation(&d.p.status, "", nil)
	if err := d.phase(capacityv1alpha1.PhaseQueued, capacityv1alpha1.ReasonBindingChanged,
		"the namespace is now governed by another policy; re-admitting"); err != nil {
		return reservation.Mutation{}, err
	}
	return reservation.Mutation{Op: reservation.OpRemove, Policy: d.own.Policy.Name, ID: d.own.Entry.ID}, nil
}

// inUse reports whether the request's entry stands for pods that exist or may
// still appear: Active, or Releasing while the rollout's pods remain. Such an
// entry is never withdrawn by a binding change; only the sweeper releases it,
// and only once ReleaseSafe holds.
func (d *decision) inUse() bool {
	switch d.own.Entry.State {
	case capacityv1alpha1.ReservationActive:
		return true
	case capacityv1alpha1.ReservationReleasing:
		return d.own.Entry.ClaimedAt != nil || reservation.RolloutStarted(d.snap.Obs)
	}
	return false
}

func (d *decision) keepActiveElsewhere(why string) (reservation.Mutation, error) {
	e := d.own.Entry
	mirrorReservation(&d.p.status, d.own.Policy.Name, e)
	d.cond(capacityv1alpha1.ConditionReserved, true, capacityv1alpha1.ReasonBindingChanged,
		"rollout in progress; reservation kept in policy "+d.own.Policy.Name+": "+why)
	d.cond(capacityv1alpha1.ConditionCapacityConflict, true, capacityv1alpha1.ReasonBindingChanged, why)
	d.p.requeue = resyncDeploying
	return reservation.Mutation{}, d.phase(capacityv1alpha1.PhaseDeploying, capacityv1alpha1.ReasonBindingChanged, why)
}

// holding: the governing policy's ledger holds this request's entry.
func (d *decision) holding(gov *capacityv1alpha1.CapacityPolicy) (reservation.Mutation, error) {
	e := d.own.Entry.DeepCopy()
	obs := d.snap.Obs
	switch e.State {
	case capacityv1alpha1.ReservationReleasing:
		if !reservation.RolloutStarted(obs) {
			// Withdrawn while unclaimed (e.g. by the sweeper): drop it and re-admit.
			d.p.requeue = time.Second
			mirrorReservation(&d.p.status, "", nil)
			return reservation.Mutation{Op: reservation.OpRemove, Policy: gov.Name, ID: e.ID},
				d.phase(capacityv1alpha1.PhaseQueued, capacityv1alpha1.ReasonReservationLost, "reservation was withdrawn; re-admitting")
		}
		mirrorReservation(&d.p.status, gov.Name, e)
		d.cond(capacityv1alpha1.ConditionReserved, false, capacityv1alpha1.ReasonReservationLost, "reservation is being released")
		d.p.requeue = resyncDeploying
		return reservation.Mutation{}, d.phase(capacityv1alpha1.PhaseDeploying, capacityv1alpha1.ReasonReservationLost,
			"rollout in progress while its reservation is being released")
	case capacityv1alpha1.ReservationActive:
		return d.active(gov, e)
	}

	// Reserved (unclaimed).
	if reservation.RolloutStarted(obs) || d.canaryStarted() {
		e.State = capacityv1alpha1.ReservationActive
		e.ClaimedAt = new(d.metaNow())
		e.ExpiresAt = nil
		e.Outstanding = reservation.RefreshOutstanding(e, obs.Target.RevisionPodsConsumed, 0)
		d.p.event(evNormal, capacityv1alpha1.ReasonRolloutStarted, "rollout of revision %s started; reservation %s is active",
			e.Identity.Revision, e.ID)
		return d.approvedWith(gov, e, capacityv1alpha1.PhaseDeploying, capacityv1alpha1.ReasonRolloutStarted,
			"rollout started; the reservation no longer lapses by time")
	}
	if msg, ok := d.flaggerAbandoned(); ok {
		// Unclaimed: no pod of the release exists, so ending it releases the entry.
		d.p.event(evNormal, capacityv1alpha1.ReasonCanaryFailed, "%s", msg)
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryFailed, msg)
	}
	if e.ExpiresAt != nil && !d.now.Before(e.ExpiresAt.Time) {
		if err := d.phase(capacityv1alpha1.PhaseExpired, capacityv1alpha1.ReasonApprovalExpired,
			"no pod of the release appeared before the approval expired"); err != nil {
			return reservation.Mutation{}, err
		}
		d.p.event(evNormal, "ReservationExpired", "unclaimed reservation %s expired", e.ID)
		return d.terminal()
	}
	if gov.Spec.Mode != capacityv1alpha1.ModeEnforce {
		// Switched to audit: audit holds no reservations.
		d.p.requeue = time.Second
		return reservation.Mutation{Op: reservation.OpRemove, Policy: gov.Name, ID: e.ID},
			d.wait(capacityv1alpha1.ReasonAuditMode, "policy switched to audit mode; the unclaimed reservation was withdrawn")
	}
	// Revalidate: the approval must still pass every check on fresh state
	// (capacity and storage), or it is revoked.
	if !d.v.ok {
		d.cond(capacityv1alpha1.ConditionCapacityConflict, true, d.v.code, d.v.msg)
		d.p.event(evWarning, capacityv1alpha1.ReasonApprovalRevoked, "approval revoked before the rollout started: %s", d.v.msg)
		mut := reservation.Mutation{Op: reservation.OpRemove, Policy: gov.Name, ID: e.ID}
		return mut, d.wait(capacityv1alpha1.ReasonApprovalRevoked, "approval revoked: "+d.v.msg)
	}
	fresh := d.entry(gov, e.CreatedAt, e.ExpiresAt)
	return d.approvedWith(gov, fresh, capacityv1alpha1.PhaseApproved, capacityv1alpha1.ReasonReserved, d.result.Message)
}

// active: a rollout is in progress. Its entry is never revoked by capacity
// changes (that would free nothing); conflicts are reported instead.
func (d *decision) active(gov *capacityv1alpha1.CapacityPolicy, e *capacityv1alpha1.LedgerReservation) (reservation.Mutation, error) {
	obs := d.snap.Obs
	if d.isFlagger() {
		// The Canary says how the rollout ended (success or rollback).
		if to, code, msg, ok := d.flaggerEnd(e); ok {
			d.p.event(evNormal, code, "%s", msg)
			return d.finish(to, code, msg)
		}
		if d.canary != nil && (d.canary.Phase == flagger.PhasePromoting || d.canary.Phase == flagger.PhaseFinalising) {
			d.cond(capacityv1alpha1.ConditionPromoted, true, capacityv1alpha1.ReasonPromotionObserved,
				"Flagger is promoting this revision to "+d.canary.PrimaryName())
		}
	} else if reservation.RolloutFinished(e.Strategy, obs) {
		d.p.event(evNormal, capacityv1alpha1.ReasonRolloutQuiescent, "the release's workloads are at rest")
		return d.finish(capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonRolloutQuiescent,
			"the release's workloads are at rest (direct request: success and rollback are not distinguished)")
	}
	e.Outstanding = reservation.RefreshOutstanding(e, obs.Target.RevisionPodsConsumed, d.promotedPods())
	e.PolicyGeneration = gov.Generation
	if !d.v.ok && !conditionTrue(d.rr.Status.Conditions, capacityv1alpha1.ConditionCapacityConflict) {
		d.p.event(evWarning, capacityv1alpha1.ReasonCapacityConflict,
			"rollout in progress but the release no longer passes its checks; the reservation is kept: %s", d.v.msg)
	}
	mut, err := d.approvedWith(gov, e, capacityv1alpha1.PhaseDeploying, capacityv1alpha1.ReasonRolloutStarted, "rollout in progress")
	if d.finishing() {
		d.p.requeue = minDuration(d.p.requeue, resyncFinishing)
	}
	return mut, err
}

// approvedWith reports an approval backed by entry e, writing e if it changed.
func (d *decision) approvedWith(gov *capacityv1alpha1.CapacityPolicy, e *capacityv1alpha1.LedgerReservation,
	to capacityv1alpha1.ReleasePhase, code, msg string) (reservation.Mutation, error) {
	if err := d.phase(to, code, msg); err != nil {
		return reservation.Mutation{}, err
	}
	if to == capacityv1alpha1.PhaseApproved && d.p.status.ApprovedAt == nil {
		d.p.status.ApprovedAt = new(d.metaNow())
	}
	mirrorReservation(&d.p.status, gov.Name, e)
	d.cond(capacityv1alpha1.ConditionApproved, true, code, "authorized by ledger entry "+e.ID+" in policy "+gov.Name)
	d.cond(capacityv1alpha1.ConditionReserved, true, string(e.State), "ledger entry "+e.ID+" is "+string(e.State))
	fits := d.v.ok
	conflictMsg := "capacity still fits and storage is compatible"
	if !fits {
		conflictMsg = d.v.msg
	}
	d.cond(capacityv1alpha1.ConditionCapacityConflict, !fits, map[bool]string{true: capacityv1alpha1.ReasonNoConflict,
		false: capacityv1alpha1.ReasonCapacityConflict}[fits], conflictMsg)
	d.p.requeue = resyncDeploying
	if e.State == capacityv1alpha1.ReservationReserved && e.ExpiresAt != nil {
		d.p.requeue = minDuration(resyncApproved, e.ExpiresAt.Sub(d.now)+time.Second)
	}
	if equality.Semantic.DeepEqual(e, d.own.Entry) {
		return reservation.Mutation{}, nil
	}
	return reservation.Mutation{Op: reservation.OpUpsert, Policy: gov.Name, Entry: e}, nil
}

// waiting: no entry yet. Audit reports; enforce queues FIFO and admits the
// head when it fits, by writing the ledger first.
func (d *decision) waiting(gov *capacityv1alpha1.CapacityPolicy) (reservation.Mutation, error) {
	rr := d.rr
	if rr.Status.Phase == capacityv1alpha1.PhaseApproved || rr.Status.Phase == capacityv1alpha1.PhaseDeploying {
		if gov.Spec.Mode == capacityv1alpha1.ModeEnforce && rr.Status.Reservation != nil {
			if rr.Status.ApprovalExpiresAt != nil && !d.now.Before(rr.Status.ApprovalExpiresAt.Time) &&
				rr.Status.Phase == capacityv1alpha1.PhaseApproved {
				// The entry was removed on expiry and the status update was lost.
				return d.finish(capacityv1alpha1.PhaseExpired, capacityv1alpha1.ReasonApprovalExpired,
					"no pod of the release appeared before the approval expired")
			}
			d.p.event(evWarning, capacityv1alpha1.ReasonApprovalWithoutLedger,
				"status says %s but the ledger holds no reservation; re-evaluating", rr.Status.Phase)
		}
	}
	if gov.Spec.Mode != capacityv1alpha1.ModeEnforce {
		return d.audit()
	}
	if msg, ok := d.flaggerAbandoned(); ok {
		d.p.event(evNormal, capacityv1alpha1.ReasonCanaryFailed, "%s", msg)
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryFailed, msg)
	}

	if rr.Status.QueuedAt != nil && gov.Spec.QueueTimeout != nil &&
		!d.now.Before(rr.Status.QueuedAt.Add(gov.Spec.QueueTimeout.Duration)) {
		d.p.event(evWarning, capacityv1alpha1.ReasonQueueTimeout, "queued longer than %s", gov.Spec.QueueTimeout.Duration)
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonQueueTimeout,
			fmt.Sprintf("queued longer than queueTimeout (%s): %s", gov.Spec.QueueTimeout.Duration, d.p.status.Reason))
	}
	var all capacityv1alpha1.ReleaseRequestList
	if err := d.r.APIReader.List(d.ctx, &all, client.InNamespace(rr.Namespace)); err != nil {
		return reservation.Mutation{}, fmt.Errorf("list ReleaseRequests: %w", err)
	}
	if dup := duplicateOf(rr, all.Items, d.binding.Policies, d.snap.Revision); dup != "" {
		return d.finish(capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonDuplicateRequest,
			fmt.Sprintf("ReleaseRequest %s already requests revision %s of %s", dup, d.snap.Revision, rr.Spec.Target.Name))
	}
	pos, head := reservation.QueuePosition(rr, all.Items, d.binding.Policies)
	d.p.status.QueuePosition = new(pos)
	d.p.requeue = resyncQueued
	if gov.Spec.QueueTimeout != nil && rr.Status.QueuedAt != nil {
		d.p.requeue = minDuration(resyncQueued, rr.Status.QueuedAt.Add(gov.Spec.QueueTimeout.Duration).Sub(d.now)+time.Second)
	}
	if pos > 1 {
		return reservation.Mutation{}, d.queued(capacityv1alpha1.ReasonQueuedBehind,
			fmt.Sprintf("position %d in the namespace queue, behind %s (strict FIFO, no backfill)", pos, head))
	}
	if n := reservation.ActiveInNamespace(d.binding.Policies, rr.Namespace, rr.UID); n >= int(gov.Spec.MaxConcurrentRollouts) {
		return reservation.Mutation{}, d.queued(capacityv1alpha1.ReasonConcurrencyLimit,
			fmt.Sprintf("%d releases hold reservations in the namespace (maxConcurrentRollouts %d)", n, gov.Spec.MaxConcurrentRollouts))
	}
	if !d.v.ok {
		return reservation.Mutation{}, d.queued(d.v.code, d.v.msg)
	}
	if len(gov.Status.Reservations) >= capacityv1alpha1.MaxLedgerEntries {
		return d.ledgerFullMut()
	}

	// Admit: write the ledger (CAS + binding check), then report.
	e := d.entry(gov, d.metaNow(), nil)
	to, code, msg := capacityv1alpha1.PhaseApproved, capacityv1alpha1.ReasonReserved, d.result.Message
	if reservation.RolloutStarted(d.snap.Obs) || d.canaryStarted() {
		e.State, e.ClaimedAt, e.ExpiresAt = capacityv1alpha1.ReservationActive, new(d.metaNow()), nil
		to, code, msg = capacityv1alpha1.PhaseDeploying, capacityv1alpha1.ReasonRolloutStarted, "the rollout already started"
	}
	d.own = &reservation.Located{Policy: gov} // no previous entry: always written
	d.p.event(evNormal, "Reserved", "reservation %s written to policy %s: %s", e.ID, gov.Name, d.result.Message)
	mut, err := d.approvedWith(gov, e, to, code, msg)
	mut.ValidateBinding = true
	return mut, err
}

func (d *decision) queued(code, msg string) error {
	if d.rr.Status.Phase != capacityv1alpha1.PhaseQueued || d.rr.Status.ReasonCode != code {
		d.p.event(evNormal, "Queued", "%s: %s", code, msg)
	}
	return d.wait(code, msg)
}

func (d *decision) ledgerFullMut() (reservation.Mutation, error) {
	return reservation.Mutation{}, d.queued(capacityv1alpha1.ReasonLedgerFull,
		fmt.Sprintf("the policy ledger holds %d entries (limit)", capacityv1alpha1.MaxLedgerEntries))
}

func (d *decision) ledgerFull() (*plan, error) {
	d.p.status = *d.rr.Status.DeepCopy()
	d.p.events = nil
	if _, err := d.ledgerFullMut(); err != nil {
		return nil, err
	}
	return d.p, nil
}

// audit reports without reserving (D10): the request is never blocked, and
// the ledger is never written. It still follows the rollout to its end (D38):
// without a ledger entry the outcome is read from the Canary (Flagger
// requests) or from the workloads (direct requests).
func (d *decision) audit() (reservation.Mutation, error) {
	msg := "audit mode: not enforced, no reservation; decision: " + d.v.msg
	if !d.v.ok && d.rr.Status.Decision != d.v.decision {
		d.p.event(evWarning, "CapacityViolation", "audit mode, not enforced: %s", d.v.msg)
	}
	if to, code, end, ok := d.auditEnd(); ok {
		d.p.event(evNormal, code, "%s", end)
		return d.finish(to, code, end)
	}
	to := capacityv1alpha1.PhaseApproved
	started := d.rr.Status.Phase == capacityv1alpha1.PhaseDeploying ||
		(d.isFlagger() && d.canaryStarted()) || (!d.isFlagger() && reservation.RolloutStarted(d.snap.Obs))
	if started {
		to = capacityv1alpha1.PhaseDeploying
	}
	if d.isFlagger() && d.canary != nil && (d.canary.Phase == flagger.PhasePromoting || d.canary.Phase == flagger.PhaseFinalising) {
		d.cond(capacityv1alpha1.ConditionPromoted, true, capacityv1alpha1.ReasonPromotionObserved,
			"Flagger is promoting this revision to "+d.canary.PrimaryName())
	}
	if started {
		d.p.requeue = minDuration(d.p.requeue, resyncDeploying)
	}
	if d.finishing() {
		d.p.requeue = minDuration(d.p.requeue, resyncFinishing)
	}
	if err := d.phase(to, capacityv1alpha1.ReasonAuditMode, msg); err != nil {
		return reservation.Mutation{}, err
	}
	if d.p.status.ApprovedAt == nil {
		d.p.status.ApprovedAt = new(d.metaNow())
	}
	mirrorReservation(&d.p.status, "", nil)
	d.cond(capacityv1alpha1.ConditionApproved, true, capacityv1alpha1.ReasonAuditMode, "audit mode never blocks a release")
	d.cond(capacityv1alpha1.ConditionReserved, false, capacityv1alpha1.ReasonAuditMode, "audit mode makes no reservations")
	return reservation.Mutation{}, nil
}

// auditEnd maps the end of an audit-mode rollout to a terminal phase. A
// Canary end counts only if it is newer than the request (D31).
func (d *decision) auditEnd() (to capacityv1alpha1.ReleasePhase, code, msg string, ok bool) {
	if d.isFlagger() {
		if d.canary == nil {
			return "", "", "", false
		}
		succeeded, ended := d.canary.EndedAfter(d.rr.CreationTimestamp.Time)
		switch {
		case !ended:
			return "", "", "", false
		case !succeeded:
			return capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryFailed,
				"audit mode: Flagger ended the rollout as " + d.canary.Phase, true
		case reservation.RolloutFinished(capacityv1alpha1.StrategyBlueGreen, d.snap.Obs):
			return capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonCanarySucceeded,
				"audit mode: Flagger promoted the revision and Green is scaled to zero", true
		}
		return "", "", "", false
	}
	if d.rr.Status.Phase == capacityv1alpha1.PhaseDeploying && reservation.RolloutFinished(strategyOf(d.rr), d.snap.Obs) {
		return capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonRolloutQuiescent,
			"audit mode: the release's workloads are at rest (direct request: success and rollback are not distinguished)", true
	}
	return "", "", "", false
}

// entry builds the ledger entry for the current evaluation.
func (d *decision) entry(gov *capacityv1alpha1.CapacityPolicy, created metav1.Time, expires *metav1.Time) *capacityv1alpha1.LedgerReservation {
	res, snap := d.result, d.snap
	if expires == nil && gov.Spec.ApprovalTTL != nil {
		expires = new(metav1.NewTime(d.now.Add(gov.Spec.ApprovalTTL.Duration)))
	}
	e := &capacityv1alpha1.LedgerReservation{
		ID:        reservation.EntryID(d.rr.UID),
		Request:   capacityv1alpha1.ReservationOwner{Namespace: d.rr.Namespace, Name: d.rr.Name, UID: d.rr.UID},
		PolicyUID: gov.UID, PolicyGeneration: gov.Generation,
		Target:   capacityv1alpha1.ReservedWorkload{Name: snap.Target.Name, UID: snap.Target.UID},
		Strategy: strategyOf(d.rr),
		Identity: capacityv1alpha1.ReleaseIdentity{Revision: res.Identity.Revision, DemandDigest: res.Identity.DemandDigest},
		PodScope: &capacityv1alpha1.ReservedPodScope{PriorityClassName: res.CandidateScope.PriorityClassName,
			BestEffort: res.CandidateScope.BestEffort, Terminating: res.CandidateScope.Terminating,
			CrossNamespaceAffinity: res.CandidateScope.CrossNamespaceAffinity},
		PodCharge: res.CandidatePod.DeepCopy(),
		Peak:      capacity.Peak(res.Stages),
		AttributablePods: map[bool]int32{true: res.AttributableCandidatePods,
			false: res.AttributablePromotedPods}[strategyOf(d.rr) == capacityv1alpha1.StrategyBlueGreen],
		Outstanding: res.Required.DeepCopy(),
		State:       capacityv1alpha1.ReservationReserved,
		CreatedAt:   created,
		ExpiresAt:   expires,
		Evidence: capacityv1alpha1.ReservationEvidence{Decision: capacityv1alpha1.Decision(res.Decision),
			ReasonCode: string(res.Reason), EvaluatedAt: d.metaNow()},
	}
	if d.st != nil {
		e.Evidence.StorageDecision = capacityv1alpha1.StorageDecision(d.st.Decision)
		e.Evidence.StorageDigest = d.st.Digest
	}
	if d.isFlagger() && e.Strategy == capacityv1alpha1.StrategyBlueGreen {
		e.AttributablePromotedPods = res.AttributablePromotedPods
	}
	if snap.Baseline != nil {
		e.Baseline = &capacityv1alpha1.ReservedWorkload{Name: snap.Baseline.Name, UID: snap.Baseline.UID}
	}
	for _, c := range res.Constraints {
		if !slices.Contains(e.Domains, c.Domain) && len(e.Domains) < 32 {
			e.Domains = append(e.Domains, c.Domain)
		}
	}
	if res.Limiting != nil {
		e.Evidence.Limiting = &capacityv1alpha1.ConstraintReference{Domain: res.Limiting.Domain, Resource: res.Limiting.Resource}
		for _, c := range res.Constraints {
			if c.Domain == res.Limiting.Domain && c.Resource == res.Limiting.Resource {
				e.Evidence.LimitingRemaining = new(c.Remaining.DeepCopy())
			}
		}
	}
	// Keep the original evaluation time when nothing material changed, so a
	// revalidation that changes nothing writes nothing.
	if d.own != nil && d.own.Entry != nil && sameDemand(d.own.Entry, e) {
		e.Evidence.EvaluatedAt = d.own.Entry.Evidence.EvaluatedAt
	}
	return e
}

func sameDemand(a, b *capacityv1alpha1.LedgerReservation) bool {
	x, y := a.DeepCopy(), b.DeepCopy()
	x.Evidence.EvaluatedAt, y.Evidence.EvaluatedAt = metav1.Time{}, metav1.Time{}
	return equality.Semantic.DeepEqual(x, y)
}

// duplicateOf returns the name of an older open request for the same target
// and revision, if any. Only one request may hold a revision's reservation.
func duplicateOf(rr *capacityv1alpha1.ReleaseRequest, all []capacityv1alpha1.ReleaseRequest,
	policies []capacityv1alpha1.CapacityPolicy, revision string) string {
	key := reservation.KeyOf(rr)
	for i := range all {
		o := &all[i]
		if o.UID == rr.UID || o.Spec.Target.Name != rr.Spec.Target.Name || o.Status.Phase.IsTerminal() ||
			o.Spec.Cancel || o.DeletionTimestamp != nil {
			continue
		}
		rev := ""
		if loc := reservation.FindEntry(policies, o.UID); loc != nil {
			rev = loc.Entry.Identity.Revision
		} else if o.Spec.ExpectedIdentity != "" {
			rev = o.Spec.ExpectedIdentity
		} else if o.Status.Identity != nil {
			rev = o.Status.Identity.Revision
		}
		if rev != "" && rev != revision {
			continue
		}
		if reservation.FindEntry(policies, o.UID) != nil || reservation.CompareQueueKeys(reservation.KeyOf(o), key) < 0 {
			return o.Name
		}
	}
	return ""
}

func conditionTrue(cs []metav1.Condition, typ string) bool {
	for _, c := range cs {
		if c.Type == typ {
			return c.Status == metav1.ConditionTrue
		}
	}
	return false
}

func strategyOf(rr *capacityv1alpha1.ReleaseRequest) capacityv1alpha1.ReleaseStrategy {
	if rr.Spec.Strategy == "" {
		return capacityv1alpha1.StrategyBlueGreen
	}
	return rr.Spec.Strategy
}

// activeGrant returns a break-glass grant that covers ns/workload and is not
// marked Expired or Invalid, in any policy (the revision lock's rule).
func activeGrant(policies []capacityv1alpha1.CapacityPolicy, ns, workload string) *capacityv1alpha1.BreakGlassGrant {
	for i := range policies {
		p := &policies[i]
		for j := range p.Spec.BreakGlass {
			g := &p.Spec.BreakGlass[j]
			if g.Namespace != ns || (g.Workload != "" && g.Workload != workload) {
				continue
			}
			ended := slices.ContainsFunc(p.Status.BreakGlass, func(s capacityv1alpha1.BreakGlassStatus) bool {
				return s.Name == g.Name && s.State != capacityv1alpha1.BreakGlassActive
			})
			if !ended {
				return g
			}
		}
	}
	return nil
}
