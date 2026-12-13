/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
	"github.com/arikle-mishmipa/capacityops/internal/integrations/flagger"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
	"github.com/arikle-mishmipa/capacityops/internal/storage"
)

const (
	maxStatusStorageItems = 16
	// resyncFinishing re-checks a Flagger rollout that is promoting or
	// finalising, whose end is not visible on any watched object.
	resyncFinishing = 5 * time.Second
)

// verdict combines the capacity decision and the preflight checks (storage).
// A release is admitted only when every check passes; the first failing check
// gives the reason.
type verdict struct {
	ok       bool
	decision capacityv1alpha1.Decision
	code     string
	msg      string
}

func combine(res *capacity.Result, st *storage.Result) verdict {
	v := verdict{ok: res.Decision == capacity.DecisionFits, decision: capacityv1alpha1.Decision(res.Decision),
		code: string(res.Reason), msg: res.Message}
	if st == nil || !st.Blocks() {
		return v
	}
	if !v.ok {
		v.msg += "; storage: " + st.Message
		return v
	}
	v.ok, v.code, v.msg = false, string(st.Reason), "storage: "+st.Message
	switch st.Decision {
	case storage.Conflict:
		v.decision = capacityv1alpha1.DecisionUnsafe
	case storage.Unsupported:
		v.decision = capacityv1alpha1.DecisionUnsupported
	default:
		v.decision = capacityv1alpha1.DecisionUnknown
	}
	return v
}

// checkStorage runs the storage preflight on the new template: Green's start
// replicas and the promoted production pods for BlueGreen, the new pods next
// to the old ones for RollingUpdate.
func (d *decision) checkStorage() error {
	rel := d.snap.Input.Release
	cand, promo := rel.CandidateReplicas, rel.BaselineReplicas
	if rel.Strategy == capacity.StrategyRollingUpdate {
		cand, promo = max(rel.BaselineReplicas, 1), 0
	}
	in, err := reservation.LoadStorage(d.ctx, d.r.APIReader, d.snap, cand, promo)
	if err != nil {
		return err
	}
	res := storage.Evaluate(in)
	d.st = &res
	fillStorage(&d.p.status, &res)
	ok := !res.Blocks()
	prev := findCondition(d.rr.Status.Conditions, capacityv1alpha1.ConditionStorageSafe)
	d.cond(capacityv1alpha1.ConditionStorageSafe, ok, string(res.Reason), res.Message)
	if !ok && (prev == nil || prev.Reason != string(res.Reason)) {
		reason := "StorageRisk"
		if d.binding.Policy() != nil && d.binding.Policy().Spec.Mode == capacityv1alpha1.ModeEnforce {
			reason = capacityv1alpha1.ReasonStorageConflict
		}
		d.p.event(evWarning, reason, "storage preflight: %s", res.Message)
	}
	return nil
}

func fillStorage(st *capacityv1alpha1.ReleaseRequestStatus, res *storage.Result) {
	a := &capacityv1alpha1.StorageAssessment{Decision: capacityv1alpha1.StorageDecision(res.Decision),
		ReasonCode: string(res.Reason), Message: truncate(res.Message, 1024), Digest: res.Digest}
	for _, v := range res.Volumes {
		if len(a.Volumes) == maxStatusStorageItems {
			break
		}
		a.Volumes = append(a.Volumes, capacityv1alpha1.StorageVolume{Volume: truncate(v.Name, 63),
			Claim: truncate(v.Claim, 253), PersistentVolume: truncate(v.PV, 253), StorageClass: truncate(v.StorageClass, 253),
			Identity: truncate(v.Identity, 256), AccessModes: v.AccessModes[:min(len(v.AccessModes), 4)],
			VolumeMode: string(v.VolumeMode), ReadOnly: v.ReadOnly, Users: v.Users})
	}
	for _, p := range res.Problems {
		if len(a.Conflicts) == maxStatusStorageItems {
			break
		}
		users := make([]string, 0, min(len(p.Users), 8))
		for _, u := range p.Users[:min(len(p.Users), 8)] {
			users = append(users, truncate(u, 253))
		}
		a.Conflicts = append(a.Conflicts, capacityv1alpha1.StorageIssue{ReasonCode: string(p.Reason),
			Volume: truncate(p.Volume, 63), Identity: truncate(p.Identity, 256),
			Stage: capacityv1alpha1.StageName(p.Stage), Users: users, Message: truncate(p.Message, 1024)})
	}
	st.Storage = a
	for _, f := range res.Findings {
		if len(st.Findings) == maxStatusFindings {
			break
		}
		st.Findings = append(st.Findings, capacityv1alpha1.Finding{Kind: capacityv1alpha1.FindingKind(f.Kind),
			Code: truncate(f.Code, 64), Message: truncate(f.Message, 1024)})
	}
}

// isFlagger reports a release whose lifecycle CapacityOps follows through its
// Flagger Canary.
func (d *decision) isFlagger() bool {
	return d.rr.Spec.Source == capacityv1alpha1.SourceFlagger && d.rr.Spec.Flagger != nil
}

// canaryStarted reports that Flagger runs the rollout: the reservation is
// claimed when Flagger starts, not only when pods are seen (§6.11).
func (d *decision) canaryStarted() bool { return d.canary != nil && d.canary.Started() }

// flaggerAbandoned reports that Flagger gave up this request's revision
// before its rollout started: the Canary failed after the request was made.
// Flagger does not call the gate for that revision again (only a new target
// change starts a rollout), so waiting for it, or reserving for it, would
// only hold capacity and the revision lock. A request made by the rollback
// hook counts a failure in the same second (the hook's 200 is what made
// Flagger fail). If Flagger does call again, the gate opens a new attempt.
func (d *decision) flaggerAbandoned() (string, bool) {
	if !d.isFlagger() || d.canary == nil || d.canaryStarted() {
		return "", false
	}
	switch d.canary.Phase {
	case flagger.PhaseFailed, flagger.PhaseTerminating, flagger.PhaseTerminated:
	default:
		return "", false
	}
	ended := d.canary.LastTransitionTime.Truncate(time.Second)
	created := d.rr.CreationTimestamp.Truncate(time.Second)
	byRollback := d.rr.Annotations[flagger.CreatedByAnnotation] == string(flagger.StageRollback)
	if !ended.After(created) && (!byRollback || ended.Before(created)) {
		return "", false
	}
	return "Flagger ended the rollout as " + d.canary.Phase + " before this revision started; " +
		"it rolls this revision out again only after a new change to the target", true
}

// promotedPods counts the promoted production pods that offset the entry.
func (d *decision) promotedPods() int32 {
	if d.snap.Obs.Baseline == nil {
		return 0
	}
	return d.snap.Obs.Baseline.PromotedPodsConsumed
}

// flaggerEnd maps the Canary's end of this rollout to a terminal phase. The
// reservation itself is released only through ReleaseSafe (terminal), even
// after Failed: a failed promotion can leave Green running (E10).
func (d *decision) flaggerEnd(e *capacityv1alpha1.LedgerReservation) (to capacityv1alpha1.ReleasePhase, code, msg string, ok bool) {
	if d.canary == nil {
		return "", "", "", false
	}
	succeeded, ended := d.canary.EndedAfter(e.CreatedAt.Time)
	switch {
	case !ended:
		return "", "", "", false
	case !succeeded:
		return capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryFailed,
			"Flagger ended the rollout as " + d.canary.Phase + "; the reservation is held until Green's pods are gone", true
	case reservation.RolloutFinished(e.Strategy, d.snap.Obs):
		return capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonCanarySucceeded,
			"Flagger promoted the revision and Green is scaled to zero", true
	}
	return "", "", "", false
}

// promotedThenReplaced handles a new target revision that arrives after
// Flagger promoted this one (seen in Kind: a release pushed seconds after
// Succeeded). The request was deployed, so it is reported as Completed, or as
// Failed if Flagger failed the promotion; it is not Superseded. Either way the
// reservation is released only through ReleaseSafe.
func (d *decision) promotedThenReplaced(live string) (to capacityv1alpha1.ReleasePhase, code, msg string, ok bool) {
	if !d.isFlagger() || !conditionTrue(d.rr.Status.Conditions, capacityv1alpha1.ConditionPromoted) {
		return "", "", "", false
	}
	since := d.rr.CreationTimestamp.Time
	if d.own != nil {
		since = d.own.Entry.CreatedAt.Time
	}
	if d.canary != nil {
		if succeeded, ended := d.canary.EndedAfter(since); ended && !succeeded {
			return capacityv1alpha1.PhaseFailed, capacityv1alpha1.ReasonCanaryFailed,
				"Flagger failed the promotion of this revision; the target has since moved to " + live, true
		}
	}
	return capacityv1alpha1.PhaseCompleted, capacityv1alpha1.ReasonCanarySucceeded,
		"Flagger promoted this revision; the target has since moved to " + live, true
}

// finishing reports a Flagger rollout near its end, to be re-checked soon.
func (d *decision) finishing() bool {
	return d.canary != nil && (d.canary.Phase == flagger.PhasePromoting || d.canary.Phase == flagger.PhaseFinalising ||
		d.canary.Phase == flagger.PhaseSucceeded || d.canary.Phase == flagger.PhaseFailed)
}

func findCondition(cs []metav1.Condition, typ string) *metav1.Condition {
	for i := range cs {
		if cs[i].Type == typ {
			return &cs[i]
		}
	}
	return nil
}
