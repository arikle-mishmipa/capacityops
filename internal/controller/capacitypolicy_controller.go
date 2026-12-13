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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Policy condition types.
const (
	ConditionLedgerHealthy     = "LedgerHealthy"
	ConditionNamespaceConflict = "NamespaceConflict"
	maxConflictingNamespaces   = 16
	resyncLedger               = 30 * time.Second
)

// CapacityPolicyReconciler maintains a policy's status and sweeps its ledger:
// it releases entries whose ReleaseRequest is gone (orphans), and on deletion
// releases every entry before removing the ledger finalizer. Entries of live
// requests are managed by the ReleaseRequest controller only (one owner).
type CapacityPolicyReconciler struct {
	client.Client
	APIReader client.Reader
	Clock     clock.PassiveClock
	Recorder  Recorder
	Store     *reservation.Store
	Backoff   wait.Backoff
}

// Reconcile sweeps one policy. Every ledger write is a compare-and-swap; a
// conflict re-reads and recomputes.
func (r *CapacityPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	backoff := r.Backoff
	if backoff.Steps == 0 {
		backoff = reservation.DefaultBackoff
	}
	requeue, err := reservation.Retry(ctx, backoff, func(ctx context.Context, _ int) (time.Duration, error) {
		return r.sweep(ctx, req.Name)
	})
	if errors.Is(err, reservation.ErrConflict) {
		return ctrl.Result{RequeueAfter: retryAfterRace}, nil
	}
	return ctrl.Result{RequeueAfter: requeue}, err
}

// sweep reads the policy, sweeps its ledger in one pass, then either removes
// the finalizer (deleting, ledger empty) or refreshes the policy status.
func (r *CapacityPolicyReconciler) sweep(ctx context.Context, name string) (time.Duration, error) {
	var p capacityv1alpha1.CapacityPolicy
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, &p); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	cur, err := r.sweepAll(ctx, &p, r.Clock.Now())
	if err != nil {
		return 0, err
	}
	if cur.DeletionTimestamp != nil {
		if len(cur.Status.Reservations) == 0 {
			return 0, r.Store.RemoveFinalizer(ctx, cur)
		}
		return resyncReleasing, nil
	}
	grantsDue, err := r.updateStatus(ctx, cur)
	if err != nil {
		return 0, err
	}
	if len(cur.Status.Reservations) > 0 {
		return minDuration(resyncLedger, grantsDue), nil
	}
	return grantsDue, nil
}

type sweepNote struct{ kind, reason, msg string }

// sweepAll decides, from one fresh read of the ledger, what to do with every
// entry that needs it (orphaned entries, and all entries while the policy is
// being deleted), and writes all of it in one compare-and-swap. A conflict
// discards the whole pass; the retry recomputes it from a fresh read.
func (r *CapacityPolicyReconciler) sweepAll(ctx context.Context, p *capacityv1alpha1.CapacityPolicy,
	now time.Time) (*capacityv1alpha1.CapacityPolicy, error) {
	deleting := p.DeletionTimestamp != nil
	var muts []reservation.Mutation
	var notes []sweepNote
	for i := range p.Status.Reservations {
		e := p.Status.Reservations[i].DeepCopy()
		orphan, err := r.orphaned(ctx, e)
		if err != nil {
			return nil, err
		}
		if !orphan && !deleting {
			continue // the request's own reconcile manages it
		}
		obs, err := reservation.Observe(ctx, r.APIReader, e, now)
		if err != nil {
			return nil, err
		}
		if ok, why := reservation.ReleaseSafe(e, obs); ok {
			logf.FromContext(ctx).Info("Releasing reservation", "policy", p.Name, "entry", e.ID, "orphan", orphan, "reason", why)
			muts = append(muts, reservation.Mutation{Op: reservation.OpRemove, Policy: p.Name, ID: e.ID})
			notes = append(notes, sweepNote{corev1.EventTypeNormal, "ReservationReleased",
				fmt.Sprintf("entry %s released: %s", e.ID, why)})
			continue
		}
		if e.State == capacityv1alpha1.ReservationReleasing {
			continue
		}
		e.State = capacityv1alpha1.ReservationReleasing
		e.ReleasingSince = new(metav1.NewTime(now))
		e.ExpiresAt = nil
		e.ReleaseReason = "RequestDeleted"
		if deleting {
			e.ReleaseReason = "PolicyDeleted"
		}
		muts = append(muts, reservation.Mutation{Op: reservation.OpUpsert, Policy: p.Name, Entry: e})
		notes = append(notes, sweepNote{corev1.EventTypeNormal, "ReservationReleasing",
			fmt.Sprintf("entry %s is releasing (%s); pods of the release remain", e.ID, e.ReleaseReason)})
	}
	if len(muts) == 0 {
		return p, nil
	}
	cur, err := r.Store.ApplyAll(ctx, p, muts)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		r.event(cur, n.kind, n.reason, "%s", n.msg)
	}
	return cur, nil
}

// orphaned reports whether an entry's ReleaseRequest is gone. A request with
// the same name but another UID is a different request: the entry is orphaned.
func (r *CapacityPolicyReconciler) orphaned(ctx context.Context, e *capacityv1alpha1.LedgerReservation) (bool, error) {
	var rr capacityv1alpha1.ReleaseRequest
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: e.Request.Namespace, Name: e.Request.Name}, &rr)
	switch {
	case apierrors.IsNotFound(err):
		return true, nil
	case err != nil:
		return false, err
	}
	return rr.UID != e.Request.UID, nil
}

// updateStatus refreshes the selected-namespace counts, the break-glass
// grant states and the conditions (CAS). It returns when the next grant
// expires (0: none).
func (r *CapacityPolicyReconciler) updateStatus(ctx context.Context, p *capacityv1alpha1.CapacityPolicy) (time.Duration, error) {
	var nss corev1.NamespaceList
	if err := r.APIReader.List(ctx, &nss); err != nil {
		return 0, err
	}
	var all capacityv1alpha1.CapacityPolicyList
	if err := r.APIReader.List(ctx, &all); err != nil {
		return 0, err
	}
	st := p.Status.DeepCopy()
	st.MatchedNamespaces, st.ConflictingNamespaces = 0, nil
	invalid := false
	for _, ns := range nss.Items {
		ok, err := reservation.Selects(p, ns.Labels)
		if err != nil {
			invalid = true
		}
		if !ok {
			continue
		}
		st.MatchedNamespaces++
		for i := range all.Items {
			o := &all.Items[i]
			if o.UID == p.UID || o.DeletionTimestamp != nil {
				continue
			}
			if other, _ := reservation.Selects(o, ns.Labels); other {
				if len(st.ConflictingNamespaces) < maxConflictingNamespaces && !slices.Contains(st.ConflictingNamespaces, ns.Name) {
					st.ConflictingNamespaces = append(st.ConflictingNamespaces, ns.Name)
				}
			}
		}
	}
	slices.Sort(st.ConflictingNamespaces)
	cond := metav1.Condition{Type: ConditionNamespaceConflict, Status: metav1.ConditionFalse, Reason: "NoOverlap",
		Message: "no selected namespace is selected by another policy", ObservedGeneration: p.Generation}
	switch {
	case invalid:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "InvalidSelector",
			"the namespaceSelector is invalid; no namespace is governed (fail closed)"
	case len(st.ConflictingNamespaces) > 0:
		cond.Status, cond.Reason = metav1.ConditionTrue, capacityv1alpha1.ReasonPolicyConflict
		cond.Message = fmt.Sprintf("namespaces also selected by another policy (no reservations are made there): %v",
			st.ConflictingNamespaces)
	}
	meta.SetStatusCondition(&st.Conditions, cond)
	ledger := metav1.Condition{Type: ConditionLedgerHealthy, Status: metav1.ConditionTrue, Reason: "WithinLimit",
		Message:            fmt.Sprintf("%d of %d ledger entries used", len(st.Reservations), capacityv1alpha1.MaxLedgerEntries),
		ObservedGeneration: p.Generation}
	if len(st.Reservations) >= capacityv1alpha1.MaxLedgerEntries {
		ledger.Status, ledger.Reason = metav1.ConditionFalse, capacityv1alpha1.ReasonLedgerFull
	}
	meta.SetStatusCondition(&st.Conditions, ledger)
	st.ObservedGeneration = p.Generation
	st.ReservationCount = int32(len(st.Reservations))
	var notes []sweepNote
	var due time.Duration
	st.BreakGlass, due, notes = breakGlassStatus(p.Spec.BreakGlass, p.Status.BreakGlass, r.Clock.Now())
	if equality.Semantic.DeepEqual(*st, p.Status) {
		return due, nil
	}
	cp := p.DeepCopy()
	cp.Status = *st
	if err := r.Status().Update(ctx, cp); err != nil {
		if apierrors.IsConflict(err) {
			return 0, fmt.Errorf("policy status: %w", reservation.ErrConflict)
		}
		return 0, err
	}
	for _, n := range notes {
		logf.FromContext(ctx).Info("Break-glass grant", "policy", p.Name, "reason", n.reason, "detail", n.msg)
		r.event(cp, n.kind, n.reason, "%s", n.msg)
	}
	return due, nil
}

func (r *CapacityPolicyReconciler) event(p *capacityv1alpha1.CapacityPolicy, kind, reason, format string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(p, nil, kind, reason, "Sweep", format, args...)
	}
}

// SetupWithManager registers the controller. Namespace changes and deleted
// ReleaseRequests trigger a sweep of every policy (there are few policies).
func (r *CapacityPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	allPolicies := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list capacityv1alpha1.CapacityPolicyList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for _, p := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Name: p.Name}})
		}
		return out
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&capacityv1alpha1.CapacityPolicy{}).
		Watches(&corev1.Namespace{}, allPolicies).
		Watches(&capacityv1alpha1.ReleaseRequest{}, allPolicies, builder.WithPredicates(predicate.Funcs{
			CreateFunc:  func(event.CreateEvent) bool { return false },
			UpdateFunc:  func(event.UpdateEvent) bool { return false },
			GenericFunc: func(event.GenericEvent) bool { return false },
			DeleteFunc:  func(event.DeleteEvent) bool { return true },
		})).
		Named("capacitypolicy").
		Complete(r)
}
