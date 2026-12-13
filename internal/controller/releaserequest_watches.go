/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// The mappers below read the informer cache only to find which requests to
// reconcile. A stale cache can delay a reconcile (the periodic resync covers
// it); it never changes a decision, because decisions use fresh reads.

// open reports whether a request still needs decisions or holds a reservation
// (terminal requests are revisited by their own resync until released).
func open(rr *capacityv1alpha1.ReleaseRequest) bool {
	return !rr.Status.Phase.IsTerminal() || rr.Status.Reservation != nil
}

func (r *ReleaseRequestReconciler) listRequests(ctx context.Context, opts ...client.ListOption) []reconcile.Request {
	var list capacityv1alpha1.ReleaseRequestList
	if err := r.List(ctx, &list, opts...); err != nil {
		logf.FromContext(ctx).Error(err, "Cannot list ReleaseRequests for a watch event")
		return nil
	}
	var out []reconcile.Request
	for i := range list.Items {
		if open(&list.Items[i]) {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: list.Items[i].Namespace, Name: list.Items[i].Name}})
		}
	}
	return out
}

// requestsInNamespace re-evaluates every open request in the object's
// namespace (quota, LimitRange and HPA changes change capacity).
func (r *ReleaseRequestReconciler) requestsInNamespace() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		return r.listRequests(ctx, client.InNamespace(o.GetNamespace()))
	})
}

// requestsInNamespaceObject maps a Namespace (label changes change the binding).
func (r *ReleaseRequestReconciler) requestsInNamespaceObject() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		return r.listRequests(ctx, client.InNamespace(o.GetName()))
	})
}

// allOpenRequests maps a CapacityPolicy change (spec or ledger) to every open
// request; their number is bounded by the queue and the ledger.
func (r *ReleaseRequestReconciler) allOpenRequests() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		return r.listRequests(ctx)
	})
}

// requestsForWorkload maps a Deployment to requests that target it or use it
// as baseline, and to all open requests of the namespace when it is another
// (possibly protected) workload.
func (r *ReleaseRequestReconciler) requestsForWorkload() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		if _, ok := o.(*appsv1.Deployment); !ok {
			return nil
		}
		return r.listRequests(ctx, client.InNamespace(o.GetNamespace()))
	})
}

// queueNeighbours wakes the other requests of a namespace when one request
// changes phase, is cancelled or is deleted, so the queue advances at once.
func (r *ReleaseRequestReconciler) queueNeighbours() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var out []reconcile.Request
		for _, req := range r.listRequests(ctx, client.InNamespace(o.GetNamespace())) {
			if req.Name != o.GetName() {
				out = append(out, req)
			}
		}
		return out
	})
}

// queueAdvancePredicate passes deletes and the updates that can advance a queue.
func queueAdvancePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			o, ok1 := e.ObjectOld.(*capacityv1alpha1.ReleaseRequest)
			n, ok2 := e.ObjectNew.(*capacityv1alpha1.ReleaseRequest)
			if !ok1 || !ok2 {
				return false
			}
			return o.Status.Phase != n.Status.Phase || o.Spec.Cancel != n.Spec.Cancel ||
				(o.Status.Reservation == nil) != (n.Status.Reservation == nil) || n.DeletionTimestamp != nil
		},
	}
}
