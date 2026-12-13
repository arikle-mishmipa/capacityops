/*
Copyright 2026 arikle-mishmipa.
*/

// Package flagger is the optional Flagger integration (architecture §3, §6.11):
// the confirm-rollout, confirm-promotion and rollback gate handlers, and the
// Canary lookups the release controller uses to follow a rollout's lifecycle.
//
// Flagger is never a compile-time or install-time dependency. Canaries are
// read as unstructured objects through the uncached API reader; when the
// Canary CRD is absent, every lookup returns ErrNotInstalled and direct
// ReleaseRequests keep working (AT19).
package flagger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// CanaryGVK is the pinned Flagger API (v1.45.0).
var CanaryGVK = schema.GroupVersionKind{Group: "flagger.app", Version: "v1beta1", Kind: "Canary"}

// ErrNotInstalled means the Canary CRD is not served by the API server.
var ErrNotInstalled = errors.New("flagger Canary API is not installed")

// Canary phases (Flagger v1.45.0 CRD enum).
const (
	PhaseInitializing     = "Initializing"
	PhaseInitialized      = "Initialized"
	PhaseWaiting          = "Waiting"
	PhaseProgressing      = "Progressing"
	PhaseWaitingPromotion = "WaitingPromotion"
	PhasePromoting        = "Promoting"
	PhaseFinalising       = "Finalising"
	PhaseSucceeded        = "Succeeded"
	PhaseFailed           = "Failed"
	PhaseTerminating      = "Terminating"
	PhaseTerminated       = "Terminated"
)

// Canary is the part of a Flagger Canary CapacityOps reads.
type Canary struct {
	Namespace, Name string
	UID             types.UID
	// TargetKind and TargetName are spec.targetRef.
	TargetKind, TargetName string
	// Phase is status.phase.
	Phase string
	// LastTransitionTime is status.lastTransitionTime. Flagger rewrites it on
	// every status write, not only on phase changes.
	LastTransitionTime time.Time
	// LastAppliedSpec and LastPromotedSpec are Flagger's hashes of the target
	// spec it last started and last promoted (status.lastAppliedSpec and
	// status.lastPromotedSpec). Equal values mean Flagger has started nothing
	// since its last promotion.
	LastAppliedSpec, LastPromotedSpec string
}

// PrimaryName is the production Deployment Flagger maintains for the target.
func (c *Canary) PrimaryName() string { return c.TargetName + "-primary" }

// Started reports that Flagger is running a rollout (analysis or promotion).
func (c *Canary) Started() bool {
	switch c.Phase {
	case PhaseProgressing, PhaseWaitingPromotion, PhasePromoting, PhaseFinalising:
		return true
	}
	return false
}

// Analysing reports the phases in which Flagger calls rollback hooks.
func (c *Canary) Analysing() bool {
	return c.Phase == PhaseProgressing || c.Phase == PhaseWaitingPromotion
}

// EndedAfter reports that the canary reached a terminal phase strictly after
// t (second resolution, as both timestamps are serialized). A terminal phase
// that is not after t belongs to an earlier release: Flagger's gate payload
// still carries the previous release's phase (Phase 1, E1).
func (c *Canary) EndedAfter(t time.Time) (succeeded, ended bool) {
	if !c.LastTransitionTime.Truncate(time.Second).After(t.Truncate(time.Second)) {
		return false, false
	}
	switch c.Phase {
	case PhaseSucceeded:
		return true, true
	case PhaseFailed, PhaseTerminating, PhaseTerminated:
		return false, true
	}
	return false, false
}

// GetCanary reads a Canary with a fresh read. It returns ErrNotInstalled when
// the CRD is absent and the API's NotFound error when the Canary is.
func GetCanary(ctx context.Context, r client.Reader, ns, name string) (*Canary, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(CanaryGVK)
	if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, u); err != nil {
		if meta.IsNoMatchError(err) || isNoResource(err) {
			return nil, fmt.Errorf("%w: %v", ErrNotInstalled, err)
		}
		return nil, err
	}
	c := &Canary{Namespace: ns, Name: name, UID: u.GetUID()}
	c.TargetKind, _, _ = unstructured.NestedString(u.Object, "spec", "targetRef", "kind")
	c.TargetName, _, _ = unstructured.NestedString(u.Object, "spec", "targetRef", "name")
	c.Phase, _, _ = unstructured.NestedString(u.Object, "status", "phase")
	c.LastAppliedSpec, _, _ = unstructured.NestedString(u.Object, "status", "lastAppliedSpec")
	c.LastPromotedSpec, _, _ = unstructured.NestedString(u.Object, "status", "lastPromotedSpec")
	if s, ok, _ := unstructured.NestedString(u.Object, "status", "lastTransitionTime"); ok && s != "" {
		var t metav1.Time
		if err := t.UnmarshalQueryParameter(s); err == nil {
			c.LastTransitionTime = t.Time
		}
	}
	return c, nil
}

// isNoResource recognises the discovery error a REST mapper may return when a
// group is unknown.
func isNoResource(err error) bool {
	var d *meta.NoResourceMatchError
	return errors.As(err, &d)
}
