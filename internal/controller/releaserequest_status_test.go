/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// The ReleaseRequest state machine (architecture §4.1), as a plain unit test.
func TestTransitionAllowed(t *testing.T) {
	terminal := []capacityv1alpha1.ReleasePhase{capacityv1alpha1.PhaseCompleted, capacityv1alpha1.PhaseFailed,
		capacityv1alpha1.PhaseExpired, capacityv1alpha1.PhaseCancelled, capacityv1alpha1.PhaseSuperseded}
	for _, from := range terminal {
		for _, to := range allPhases {
			if got := transitionAllowed(from, to); got != (from == to) {
				t.Errorf("%s -> %s = %v: terminal phases never change", from, to, got)
			}
		}
	}
	for _, from := range []capacityv1alpha1.ReleasePhase{"", capacityv1alpha1.PhaseRequested,
		capacityv1alpha1.PhaseQueued, capacityv1alpha1.PhaseApproved} {
		for _, to := range allPhases {
			if !transitionAllowed(from, to) {
				t.Errorf("%q -> %s refused: waiting and approved phases may reach any phase (crash recovery)", from, to)
			}
		}
	}
	deploying := map[capacityv1alpha1.ReleasePhase]bool{
		capacityv1alpha1.PhaseRequested: false, capacityv1alpha1.PhaseExpired: false,
		capacityv1alpha1.PhaseQueued: true, capacityv1alpha1.PhaseApproved: true, capacityv1alpha1.PhaseDeploying: true,
		capacityv1alpha1.PhaseCompleted: true, capacityv1alpha1.PhaseFailed: true, capacityv1alpha1.PhaseCancelled: true,
		capacityv1alpha1.PhaseSuperseded: true,
	}
	for to, want := range deploying {
		if got := transitionAllowed(capacityv1alpha1.PhaseDeploying, to); got != want {
			t.Errorf("Deploying -> %s = %v, want %v", to, got, want)
		}
	}
}

func TestSetPhaseTimestamps(t *testing.T) {
	now := metav1.Now()
	st := capacityv1alpha1.ReleaseRequestStatus{QueuePosition: new(int32(3))}
	if err := setPhase(&st, capacityv1alpha1.PhaseRequested, capacityv1alpha1.PhaseQueued, "Q", "queued", now); err != nil {
		t.Fatal(err)
	}
	if st.QueuedAt == nil || st.CompletedAt != nil {
		t.Fatalf("queued: %+v", st)
	}
	if err := setPhase(&st, capacityv1alpha1.PhaseQueued, capacityv1alpha1.PhaseCancelled, "C", "cancelled", now); err != nil {
		t.Fatal(err)
	}
	if st.CompletedAt == nil || st.QueuePosition != nil {
		t.Fatalf("terminal: %+v", st)
	}
	if err := setPhase(&st, capacityv1alpha1.PhaseCancelled, capacityv1alpha1.PhaseApproved, "A", "", now); err == nil {
		t.Fatal("a terminal phase changed")
	}
}
