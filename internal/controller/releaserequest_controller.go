/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Recorder emits Kubernetes events (k8s.io/client-go/tools/events.EventRecorder
// satisfies it).
type Recorder interface {
	Eventf(regarding runtime.Object, related runtime.Object, eventtype, reason, action, note string, args ...any)
}

// Resync intervals: event-driven reconciles do most of the work; these only
// bound how long a state that is not watched (pods) can go unobserved.
const (
	resyncApproved  = 30 * time.Second
	resyncDeploying = 30 * time.Second
	resyncQueued    = 60 * time.Second
	resyncReleasing = 15 * time.Second
	retryAfterRace  = 2 * time.Second
)

// ReleaseRequestReconciler drives a ReleaseRequest through its lifecycle
// against the authoritative ledger (architecture §4, §6). Decisions use only
// fresh reads (APIReader); the cached client serves watches and event mapping.
type ReleaseRequestReconciler struct {
	client.Client
	// APIReader is uncached. Every decision input is read through it.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Clock     clock.PassiveClock
	Recorder  Recorder
	Store     *reservation.Store
	// Backoff bounds compare-and-swap retries (reservation.DefaultBackoff when zero).
	Backoff wait.Backoff
}

// +kubebuilder:rbac:groups=capacity.capacityops.io,resources=releaserequests,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=capacity.capacityops.io,resources=releaserequests/status,verbs=get;update
// +kubebuilder:rbac:groups=capacity.capacityops.io,resources=capacitypolicies,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=capacity.capacityops.io,resources=capacitypolicies/status,verbs=get;update
// +kubebuilder:rbac:groups=capacity.capacityops.io,resources=capacitypolicies/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces;pods;resourcequotas;limitranges,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments;replicasets,verbs=get;list;watch
// +kubebuilder:rbac:groups=autoscaling,resources=horizontalpodautoscalers,verbs=get;list;watch
// +kubebuilder:rbac:groups=node.k8s.io,resources=runtimeclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=flagger.app,resources=canaries,verbs=get

type relEvent struct {
	kind, reason, note string
}

// plan is the outcome of one decision attempt.
type plan struct {
	rr      *capacityv1alpha1.ReleaseRequest
	status  capacityv1alpha1.ReleaseRequestStatus
	events  []relEvent
	requeue time.Duration
	// evaluated and v carry the fresh capacity and storage verdict, when the
	// decision evaluated them (the promotion re-check of the Flagger gate).
	evaluated bool
	v         verdict
}

func (p *plan) event(kind, reason, format string, args ...any) {
	p.events = append(p.events, relEvent{kind, reason, fmt.Sprintf(format, args...)})
}

// Reconcile runs one decision. The ledger is written first (compare-and-swap)
// and the ReleaseRequest status second, so a crash in between leaves a ledger
// entry that the next reconcile completes or withdraws; status alone never
// authorizes anything.
func (r *ReleaseRequestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	_, res, err := r.run(ctx, req.NamespacedName)
	return res, err
}

// run is one reconcile. It also returns the decision's plan (nil when nothing
// was decided), for the Flagger gate.
func (r *ReleaseRequestReconciler) run(ctx context.Context, key types.NamespacedName) (*plan, ctrl.Result, error) {
	log := logf.FromContext(ctx)
	backoff := r.Backoff
	if backoff.Steps == 0 {
		backoff = reservation.DefaultBackoff
	}
	p, err := reservation.Retry(ctx, backoff, func(ctx context.Context, _ int) (*plan, error) {
		return r.attempt(ctx, key)
	})
	switch {
	case errors.Is(err, reservation.ErrBindingChanged):
		log.Info("Namespace binding changed during admission; retrying")
		return nil, ctrl.Result{RequeueAfter: retryAfterRace}, nil
	case errors.Is(err, reservation.ErrConflict):
		log.Info("Ledger contention: retries exhausted; requeueing", "error", err.Error())
		return nil, ctrl.Result{RequeueAfter: retryAfterRace}, nil
	case err != nil:
		return nil, ctrl.Result{}, err
	case p == nil:
		return nil, ctrl.Result{}, nil
	}
	for _, e := range p.events {
		if r.Recorder != nil {
			r.Recorder.Eventf(p.rr, nil, e.kind, e.reason, "Reconcile", "%s", e.note)
		}
	}
	if statusChanged(p.rr.Status, p.status) {
		updated := p.rr.DeepCopy()
		updated.Status = p.status
		now := r.Clock.Now()
		updated.Status.LastEvaluatedAt = new(metav1.NewTime(now))
		updated.Status.ObservedGeneration = p.rr.Generation
		// Update carries the resourceVersion read for the decision: if the
		// request changed meanwhile (e.g. cancel was set), this fails and the
		// next reconcile decides again.
		if err := r.Status().Update(ctx, updated); err != nil {
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				return p, ctrl.Result{RequeueAfter: time.Second}, nil
			}
			return p, ctrl.Result{}, fmt.Errorf("update ReleaseRequest status: %w", err)
		}
		log.Info("ReleaseRequest status updated", "phase", string(p.status.Phase), "reasonCode", p.status.ReasonCode)
	}
	return p, ctrl.Result{RequeueAfter: p.requeue}, nil
}

// attempt reads everything fresh, decides, and applies the ledger mutation
// with compare-and-swap. On conflict it returns reservation.ErrConflict and is
// run again from scratch.
func (r *ReleaseRequestReconciler) attempt(ctx context.Context, key types.NamespacedName) (*plan, error) {
	var rr capacityv1alpha1.ReleaseRequest
	if err := r.APIReader.Get(ctx, key, &rr); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if rr.DeletionTimestamp != nil {
		return nil, nil // nothing to decide; the policy sweeper releases orphaned entries
	}
	binding, err := reservation.ResolveBinding(ctx, r.APIReader, rr.Namespace)
	if err != nil {
		return nil, err
	}
	d := &decision{r: r, ctx: ctx, now: r.Clock.Now(), rr: &rr, binding: binding,
		own: reservation.FindEntry(binding.Policies, rr.UID),
		p:   &plan{rr: &rr, status: *rr.Status.DeepCopy()}}
	mut, err := d.decide()
	if err != nil {
		return nil, err
	}
	d.p.evaluated, d.p.v = d.evaluated, d.v
	if mut.Op != reservation.OpNone {
		target := binding.Get(mut.Policy)
		if target == nil {
			return nil, fmt.Errorf("policy %s vanished: %w", mut.Policy, reservation.ErrConflict)
		}
		if _, err := r.Store.Apply(ctx, target, mut); err != nil {
			if errors.Is(err, reservation.ErrLedgerFull) {
				return d.ledgerFull()
			}
			return nil, err
		}
	}
	return d.p, nil
}

// SetupWithManager registers the controller and its watches. Watches only
// trigger reconciles; they never feed decisions.
func (r *ReleaseRequestReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&capacityv1alpha1.ReleaseRequest{}).
		Watches(&capacityv1alpha1.ReleaseRequest{}, r.queueNeighbours(), builder.WithPredicates(queueAdvancePredicate())).
		Watches(&capacityv1alpha1.CapacityPolicy{}, r.allOpenRequests()).
		Watches(&corev1.ResourceQuota{}, r.requestsInNamespace()).
		Watches(&corev1.LimitRange{}, r.requestsInNamespace()).
		Watches(&corev1.Namespace{}, r.requestsInNamespaceObject()).
		Watches(&autoscalingv2.HorizontalPodAutoscaler{}, r.requestsInNamespace()).
		Watches(&corev1.PersistentVolumeClaim{}, r.requestsInNamespace()).
		Watches(&appsv1.Deployment{}, r.requestsForWorkload()).
		Named("releaserequest").
		Complete(r)
}
