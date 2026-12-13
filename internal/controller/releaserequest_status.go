/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
)

// Status list limits, matching the CRD schema.
const (
	maxStatusConstraints = 128
	maxStatusFindings    = 32
	maxStatusStages      = 8
)

// legalTransitions is the ReleaseRequest state machine (architecture §4).
// A phase may always stay where it is. Terminal phases never change. Waiting
// and approved phases may reach any phase, because recovery after a crash
// between the ledger write and the status write can skip intermediate phases
// (the ledger is authoritative). Deploying never returns to Requested or
// Expired: an active reservation never lapses by time.
var legalTransitions = map[capacityv1alpha1.ReleasePhase][]capacityv1alpha1.ReleasePhase{
	"":                              allPhases,
	capacityv1alpha1.PhaseRequested: allPhases,
	capacityv1alpha1.PhaseQueued:    allPhases,
	capacityv1alpha1.PhaseApproved:  allPhases,
	// Deploying -> Queued/Approved: the ledger lost the entry and the release
	// is re-admitted (fail closed).
	capacityv1alpha1.PhaseDeploying: {capacityv1alpha1.PhaseQueued, capacityv1alpha1.PhaseApproved,
		capacityv1alpha1.PhaseCompleted, capacityv1alpha1.PhaseFailed, capacityv1alpha1.PhaseSuperseded,
		capacityv1alpha1.PhaseCancelled},
}

var allPhases = []capacityv1alpha1.ReleasePhase{capacityv1alpha1.PhaseRequested, capacityv1alpha1.PhaseQueued,
	capacityv1alpha1.PhaseApproved, capacityv1alpha1.PhaseDeploying, capacityv1alpha1.PhaseCompleted,
	capacityv1alpha1.PhaseFailed, capacityv1alpha1.PhaseExpired, capacityv1alpha1.PhaseCancelled,
	capacityv1alpha1.PhaseSuperseded}

// transitionAllowed reports whether from -> to is a legal phase change.
func transitionAllowed(from, to capacityv1alpha1.ReleasePhase) bool {
	if from == to {
		return true
	}
	return slices.Contains(legalTransitions[from], to)
}

// setPhase moves the desired status to phase with a reason, recording the
// phase's timestamps. It returns an error for an illegal transition (a bug).
func setPhase(st *capacityv1alpha1.ReleaseRequestStatus, from, to capacityv1alpha1.ReleasePhase,
	code, message string, now metav1.Time) error {
	if !transitionAllowed(from, to) {
		return fmt.Errorf("illegal phase transition %q -> %q", from, to)
	}
	st.Phase, st.ReasonCode, st.Reason = to, code, message
	switch to {
	case capacityv1alpha1.PhaseQueued:
		if st.QueuedAt == nil {
			st.QueuedAt = &now
		}
	case capacityv1alpha1.PhaseApproved, capacityv1alpha1.PhaseDeploying:
		st.QueuePosition = nil
	}
	if to.IsTerminal() {
		st.QueuePosition = nil
		if st.CompletedAt == nil {
			st.CompletedAt = &now
		}
	}
	return nil
}

func setCondition(st *capacityv1alpha1.ReleaseRequestStatus, gen int64, typ string, ok bool, reason, msg string) {
	s := metav1.ConditionFalse
	if ok {
		s = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&st.Conditions, metav1.Condition{Type: typ, Status: s, Reason: reason,
		Message: truncate(msg, 32768), ObservedGeneration: gen})
}

// fillEvaluation copies an engine result into the status.
func fillEvaluation(st *capacityv1alpha1.ReleaseRequestStatus, res *capacity.Result) {
	st.Decision = capacityv1alpha1.Decision(res.Decision)
	st.Identity = nil
	if res.Identity.Revision != "" {
		st.Identity = &capacityv1alpha1.ReleaseIdentity{Revision: res.Identity.Revision, DemandDigest: res.Identity.DemandDigest}
	}
	if res.CandidateReplicas > 0 {
		st.CandidateReplicas = new(res.CandidateReplicas)
	} else {
		st.CandidateReplicas = nil
	}
	st.CandidatePodCharge = res.CandidatePod.DeepCopy()
	st.Required = res.Required.DeepCopy()
	st.ProtectedHeadroom = res.ProtectedHeadroom.DeepCopy()
	st.Available = res.Available.DeepCopy()
	st.Stages = nil
	for _, s := range res.Stages {
		if len(st.Stages) == maxStatusStages {
			break
		}
		st.Stages = append(st.Stages, capacityv1alpha1.StageDemand{Name: capacityv1alpha1.StageName(s.Name),
			Additional: s.Additional.DeepCopy(), Reserved: s.Reserved, Description: truncate(s.Description, 512)})
	}
	st.Constraints = nil
	for _, c := range res.Constraints {
		if len(st.Constraints) == maxStatusConstraints {
			break
		}
		ce := capacityv1alpha1.ConstraintEvaluation{Domain: truncate(c.Domain, 512), Resource: c.Resource,
			Status: capacityv1alpha1.ConstraintStatus(c.Status), Message: truncate(c.Message, 512)}
		if c.Status == capacity.StatusEvaluated {
			ce.Hard, ce.Used, ce.Reserved = new(c.Hard.DeepCopy()), new(c.Used.DeepCopy()), new(c.Reserved.DeepCopy())
			ce.Headroom, ce.Required, ce.Remaining = new(c.Headroom.DeepCopy()), new(c.Required.DeepCopy()), new(c.Remaining.DeepCopy())
			ce.Fits = new(c.Fits)
		}
		st.Constraints = append(st.Constraints, ce)
	}
	st.LimitingConstraint = nil
	if res.Limiting != nil {
		st.LimitingConstraint = &capacityv1alpha1.ConstraintReference{Domain: truncate(res.Limiting.Domain, 512),
			Resource: res.Limiting.Resource}
	}
	st.Findings = nil
	for _, f := range res.Findings {
		if len(st.Findings) == maxStatusFindings {
			break
		}
		st.Findings = append(st.Findings, capacityv1alpha1.Finding{Kind: capacityv1alpha1.FindingKind(f.Kind),
			Code: truncate(f.Code, 64), Message: truncate(f.Message, 1024)})
	}
}

// mirrorReservation copies a ledger entry into the status (for humans only).
func mirrorReservation(st *capacityv1alpha1.ReleaseRequestStatus, policy string, e *capacityv1alpha1.LedgerReservation) {
	if e == nil {
		st.Reservation = nil
		st.ApprovalExpiresAt = nil
		return
	}
	st.Reservation = &capacityv1alpha1.Reservation{ID: e.ID, Policy: policy, State: e.State,
		Resources: e.Outstanding.DeepCopy(), Peak: e.Peak.DeepCopy(),
		ReservedAt: new(e.CreatedAt), ExpiresAt: e.ExpiresAt.DeepCopy()}
	st.ApprovalExpiresAt = e.ExpiresAt.DeepCopy()
}

// statusChanged compares two statuses, ignoring lastEvaluatedAt, so a
// reconcile that changes nothing writes nothing (no self-triggered loop).
func statusChanged(a, b capacityv1alpha1.ReleaseRequestStatus) bool {
	a.LastEvaluatedAt, b.LastEvaluatedAt = nil, nil
	return !equality.Semantic.DeepEqual(a, b)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// minDuration returns the smallest positive duration, or 0.
func minDuration(ds ...time.Duration) time.Duration {
	var out time.Duration
	for _, d := range ds {
		if d > 0 && (out == 0 || d < out) {
			out = d
		}
	}
	return out
}
