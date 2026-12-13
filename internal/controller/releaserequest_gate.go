/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

var _ flagger.Decider = &ReleaseRequestReconciler{}

// Gate answers one Flagger gate call for the ReleaseRequest key (architecture
// §3, §6.11). It runs one decision exactly like a reconcile (ledger
// compare-and-swap first, status second), then answers from the ledger with
// fresh reads: reservation.Authorize is the only rule that can allow. At
// confirm-promotion the fresh evaluation must also still pass (capacity and
// storage), or the promotion is held; holding never releases the reservation.
func (r *ReleaseRequestReconciler) Gate(ctx context.Context, key types.NamespacedName, stage flagger.Stage) (flagger.Verdict, error) {
	p, _, err := r.run(ctx, key)
	if err != nil {
		return flagger.Verdict{}, err
	}
	var rr capacityv1alpha1.ReleaseRequest
	if err := r.APIReader.Get(ctx, key, &rr); err != nil {
		return flagger.Verdict{}, fmt.Errorf("read ReleaseRequest: %w", err)
	}
	binding, err := reservation.ResolveBinding(ctx, r.APIReader, rr.Namespace)
	if err != nil {
		return flagger.Verdict{}, err
	}
	gov := binding.Policy()
	if gov == nil {
		v := flagger.Verdict{Code: capacityv1alpha1.ReasonNoPolicy, Message: "no CapacityPolicy governs namespace " + rr.Namespace}
		if c := binding.Conflict(); c != "" {
			v.Code, v.Message = capacityv1alpha1.ReasonPolicyConflict, c
		}
		return v, nil
	}
	live := ""
	var target appsv1.Deployment
	switch err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: rr.Namespace, Name: rr.Spec.Target.Name}, &target); {
	case err == nil && (rr.Spec.Target.UID == "" || rr.Spec.Target.UID == target.UID):
		live = reservation.RevisionOf(&target)
	case client.IgnoreNotFound(err) != nil:
		return flagger.Verdict{}, fmt.Errorf("read target: %w", err)
	}
	v := flagger.Verdict{Mode: string(gov.Spec.Mode),
		Definite: !rr.Status.Phase.IsTerminal() && live != "" && (rr.Spec.ExpectedIdentity == "" || rr.Spec.ExpectedIdentity == live)}
	if gov.Spec.Mode != capacityv1alpha1.ModeEnforce {
		v.Allowed, v.Code, v.Message = true, capacityv1alpha1.ReasonAuditMode, "audit mode never blocks: "+rr.Status.Reason
		return v, nil
	}
	auth := reservation.Authorize(gov, binding.Policies, rr.UID, live, r.Clock.Now())
	if !auth.Allowed {
		v.Code, v.Message = rr.Status.ReasonCode, auth.Reason
		if v.Code == "" {
			v.Code = capacityv1alpha1.ReasonRevisionUnauthorized
		}
		if rr.Status.Reason != "" {
			v.Message += "; " + rr.Status.Reason
		}
		return v, nil
	}
	if stage == flagger.StagePromotion && (p == nil || !p.evaluated || !p.v.ok) {
		msg := "the promotion could not be re-evaluated"
		if p != nil && p.evaluated {
			msg = p.v.msg
		}
		v.Code, v.Message = capacityv1alpha1.ReasonPromotionHeld, "promotion held, reservation kept: "+msg
		return v, nil
	}
	v.Allowed, v.Code, v.Message = true, capacityv1alpha1.ReasonReserved, auth.Reason+" in policy "+gov.Name
	return v, nil
}

// NamespaceMode returns the mode of the policy governing ns, or "" when no
// single policy governs it.
func (r *ReleaseRequestReconciler) NamespaceMode(ctx context.Context, ns string) (string, error) {
	b, err := reservation.ResolveBinding(ctx, r.APIReader, ns)
	if err != nil || b.Policy() == nil {
		return "", err
	}
	return string(b.Policy().Spec.Mode), nil
}
