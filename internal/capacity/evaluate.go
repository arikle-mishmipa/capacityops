/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Assumption codes that are always reported, so a decision never reads as more
// than it is.
const (
	codeQuotaOnly            = "QuotaOnlyNotScheduling"
	codeNoMutatingWebhooks   = "NoResourceMutatingWebhooks"
	codeTerminatingCharged   = "TerminatingPodsStayCharged"
	codeCandidateGrowth      = "CandidateHPAGrowthNotReserved"
	codeNoRecentScaleEvents  = "HPANoRecentScaleEvents"
	codeObjectCountNotUsed   = "ObjectCountNotCreated"
	codeRollbackInterrupted  = "RollbackAfterInterruptedPromotion"
	codePromotionNotReserved = "PromotionNotReserved"
	codeDuplicateProtected   = "ProtectedWorkloadIsRelease"
	codeUnsupportedScope     = "UnsupportedQuotaScope"
	codeUnsupportedResource  = "UnsupportedQuotaResource"
	codeReplicaSetQuota      = "ReplicaSetCountQuota"
	codeQuotaStatusUnknown   = "QuotaStatusUnknown"
	codeCandidateBeyondPlan  = "CandidateBeyondPlan"
)

// admissionRejectMsg prefixes constraint messages for pods admission would refuse.
const admissionRejectMsg = "admission would reject the pod: "

// Evaluate computes the capacity decision for a release. It is pure and
// deterministic.
func Evaluate(in Input) Result {
	res := Result{}
	if f := validate(in); len(f) > 0 {
		res.Findings = f
		res.Decision, res.Reason = DecisionUnknown, ReasonInvalidInput
		res.Message = "invalid input: " + f[0].Message
		sortFindings(res.Findings)
		return res
	}
	rel := in.Release
	ns := rel.Namespace
	lrs := in.LimitRanges[ns]

	// Per-pod charges of the new and the production template.
	cand := ChargePod(rel.Workload.Template, lrs, in.RuntimeClasses)
	res.Findings = append(res.Findings, cand.Findings...)
	res.CandidatePod = cand.Usage
	res.CandidateScope = cand.Scope
	var base PodCharge
	var baseUsage corev1.ResourceList
	if rel.Baseline != nil {
		base = ChargePod(*rel.Baseline, lrs, in.RuntimeClasses)
		baseUsage = base.Usage
		for _, f := range base.Findings {
			if f.Kind == FindingUnsupported {
				res.Findings = append(res.Findings, f)
			}
		}
	}

	baselineExtra, headroom, sources, fs := protection(in, cand, base, rel.Baseline != nil)
	res.Headroom = headroom
	res.Findings = append(res.Findings, fs...)

	// Rollout stages.
	res.CandidateReplicas = rel.CandidateReplicas
	res.Stages = stages(in.Policy, rel, cand.Usage, baselineExtra)
	res.AttributableCandidatePods, res.AttributablePromotedPods = AttributablePods(rel, baselineExtra)
	res.Required = Outstanding(Peak(res.Stages), cand.Usage,
		min(rel.ExistingCandidatePods, res.AttributableCandidatePods)+min(rel.ExistingPromotedPods, res.AttributablePromotedPods))
	if rel.Strategy == StrategyBlueGreen && rel.ExistingCandidatePods > rel.CandidateReplicas {
		res.Findings = append(res.Findings, Finding{Kind: FindingAssumption, Code: codeCandidateBeyondPlan,
			Message: fmt.Sprintf("Green runs %d pods but the plan reserved %d; the extra pods are in quota usage and do not reduce the remaining demand",
				rel.ExistingCandidatePods, rel.CandidateReplicas)})
	}
	res.Identity = Identity{
		Revision:     RevisionIdentity(rel.Workload),
		DemandDigest: demandDigest(cand.Usage, baseUsage, cand.Scope, rel.CandidateReplicas, rel.BaselineReplicas, rel.Strategy),
	}
	if rel.CandidateHPA != nil && rel.Strategy == StrategyBlueGreen {
		res.Findings = append(res.Findings, Finding{Kind: FindingAssumption, Code: codeCandidateGrowth,
			Message: fmt.Sprintf("Green starts at %d replicas; growth by its HPA %s during analysis (up to %d) is not reserved",
				rel.CandidateReplicas, rel.CandidateHPA.Name, rel.CandidateHPA.MaxReplicas)})
	}
	if !in.Policy.ReservePromotion {
		res.Findings = append(res.Findings, Finding{Kind: FindingAssumption, Code: codePromotionNotReserved,
			Message: "promotion, rollback and cleanup demand is not part of this approval (policy); a later promotion may be refused by quota"})
	}

	// Constraints.
	for _, c := range sortedConstraints(in.Constraints) {
		if !c.covers(ns) {
			continue
		}
		res.Constraints = append(res.Constraints, evaluateConstraint(in.Policy, c, cand, res.Required,
			func(sc PodScope) bool {
				ok, err := matchScopes(c, sc)
				return ok && err == nil
			}, loads(c, sources, in.Reservations))...)
	}
	summarize(&res)
	res.Limiting = limiting(res.Constraints)
	res.Findings = append(res.Findings, standardAssumptions(rel)...)
	decide(&res, cand)
	sortFindings(res.Findings)
	return res
}

// headroomSource is protected production growth: pods of perPod charge in a
// namespace, whose pods may have any of scopes.
type headroomSource struct {
	namespace string
	pods      int32
	perPod    corev1.ResourceList
	scopes    []PodScope
}

// protection computes protected production growth: for the release's own
// production workload (its growth may use either template, so the larger
// charge counts) and for other protected workloads.
func protection(in Input, cand, base PodCharge, hasBase bool) (int32, []HeadroomEntry, []headroomSource, []Finding) {
	rel := in.Release
	mode := in.Policy.Protection.Mode
	var baselineExtra int32
	var entries []HeadroomEntry
	var sources []headroomSource
	var fs []Finding
	if rel.BaselineHPA != nil {
		pods, note := protectedPods(in.Policy.Protection, rel.BaselineReplicas, rel.BaselineHPA)
		baselineExtra = pods
		perPod := maxOf(cand.Usage, base.Usage)
		entries = append(entries, HeadroomEntry{Workload: rel.BaselineName, HPA: rel.BaselineHPA.Name,
			Mode: mode, Pods: pods, PerPod: perPod, Note: note})
		scopes := []PodScope{cand.Scope}
		if hasBase {
			scopes = append(scopes, base.Scope)
		}
		sources = append(sources, headroomSource{rel.Namespace, pods, perPod, scopes})
	}
	for _, w := range sortedProtected(in.Protected) {
		if w.Namespace == rel.Namespace && w.Name != "" && w.Name == rel.BaselineName {
			fs = append(fs, Finding{Kind: FindingInfo, Code: codeDuplicateProtected,
				Message: fmt.Sprintf("protected workload %s is the release's production workload; counted once", w.Name)})
			continue
		}
		if w.HPA == nil {
			continue
		}
		pods, note := protectedPods(in.Policy.Protection, w.CurrentReplicas, w.HPA)
		charge := ChargePod(w.Template, in.LimitRanges[w.Namespace], in.RuntimeClasses)
		entries = append(entries, HeadroomEntry{Workload: w.Name, HPA: w.HPA.Name,
			Mode: mode, Pods: pods, PerPod: charge.Usage, Note: note})
		sources = append(sources, headroomSource{w.Namespace, pods, charge.Usage, []PodScope{charge.Scope}})
	}
	if len(entries) > 0 && mode == ProtectionNextScaleUp {
		fs = append(fs, Finding{Kind: FindingAssumption, Code: codeNoRecentScaleEvents,
			Message: "NextScaleUp assumes no scale-up in the HPA's current period (largest step) and protects one step only"})
	}
	return baselineExtra, entries, sources, fs
}

// loads returns the protected headroom and other releases' reservations that a
// constraint carries, per resource.
func loads(c Constraint, sources []headroomSource, reservations []Reservation) headroomFn {
	return func(r corev1.ResourceName) (resource.Quantity, resource.Quantity) {
		headroom := resource.Quantity{Format: resource.DecimalSI}
		for _, s := range sources {
			if !c.covers(s.namespace) || !anyScopeMatches(c, s.scopes) {
				continue
			}
			headroom.Add(mulQuantity(get(s.perPod, r), int64(s.pods)))
		}
		reserved := resource.Quantity{Format: resource.DecimalSI}
		for _, rv := range reservations {
			if !c.covers(rv.Namespace) {
				continue
			}
			if rv.Scope != nil {
				if ok, err := matchScopes(c, *rv.Scope); err == nil && !ok {
					continue
				}
			}
			reserved.Add(get(rv.Outstanding, r))
		}
		return headroom, reserved
	}
}

// summarize fills the per-resource totals over evaluated constraints:
// the largest protected headroom and the smallest capacity left before this
// release.
func summarize(res *Result) {
	res.ProtectedHeadroom = corev1.ResourceList{}
	res.Available = corev1.ResourceList{}
	for _, cr := range res.Constraints {
		if cr.Status != StatusEvaluated {
			continue
		}
		maxInto(res.ProtectedHeadroom, corev1.ResourceList{cr.Resource: cr.Headroom})
		avail := cr.Remaining.DeepCopy()
		avail.Add(cr.Required)
		if cur, ok := res.Available[cr.Resource]; !ok || avail.Cmp(cur) < 0 {
			res.Available[cr.Resource] = avail
		}
	}
}

func anyScopeMatches(c Constraint, scopes []PodScope) bool {
	for _, s := range scopes {
		if ok, err := matchScopes(c, s); err != nil || ok {
			return true // unknown scope: count it (conservative)
		}
	}
	return false
}

// stages computes the additional quota charge of each rollout stage over the
// usage before the release, for the new pod charge pNew.
//
// BlueGreen (Flagger kubernetes provider), N_g = candidate replicas,
// N_p = production replicas plus protected production growth h:
//
//	Candidate  G       = N_g x P_new
//	Validation G       (Green HPA growth not reserved: assumption)
//	Promotion  G + S,  S = (N_p + h) x P_new   (old pods stay charged while terminating)
//	Rollback   G + S   (restoring production after promotion: new-template pods stay charged
//	                    while the old template comes back; aborting before promotion adds nothing)
//	Cleanup    G + S   (held until Green and replaced pods are gone; creates nothing)
//
// RollingUpdate: no candidate workload; Promotion = Rollback = Cleanup = S.
func stages(p Policy, rel Release, pNew corev1.ResourceList, baselineExtra int32) []Stage {
	np := int64(rel.BaselineReplicas) + int64(baselineExtra)
	s := scaled(pNew, np)
	var out []Stage
	g := corev1.ResourceList{}
	if rel.Strategy == StrategyBlueGreen {
		g = scaled(pNew, int64(rel.CandidateReplicas))
		out = append(out,
			Stage{Name: StageCandidate, Additional: g, Reserved: true,
				Description: fmt.Sprintf("%d Green pods of the new template", rel.CandidateReplicas)},
			Stage{Name: StageValidation, Additional: cloneList(g), Reserved: true,
				Description: "Green runs during analysis; HPA growth of Green is not included"})
	}
	gs := cloneList(g)
	addInto(gs, s)
	desc := fmt.Sprintf("%d production pods replaced by the new template while the old pods stay charged until gone", np)
	out = append(out,
		Stage{Name: StagePromotion, Additional: gs, Reserved: p.ReservePromotion, Description: desc},
		Stage{Name: StageRollback, Additional: cloneList(gs), Reserved: p.ReservePromotion,
			Description: "restoring the previous template after promotion; an abort before promotion only removes Green"},
		Stage{Name: StageCleanup, Additional: cloneList(gs), Reserved: p.ReservePromotion,
			Description: "no new pods; charges stay until Green and replaced pods have terminated"})
	return out
}

type headroomFn func(corev1.ResourceName) (headroom, reserved resource.Quantity)

func evaluateConstraint(policy Policy, c Constraint, cand PodCharge, required corev1.ResourceList,
	matches func(PodScope) bool, hr headroomFn) []ConstraintResult {
	id := c.ID()
	var out []ConstraintResult
	names := sortedNames(c.Hard)
	for _, n := range c.Unsynced {
		if _, ok := c.Hard[n]; !ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)

	if _, err := matchScopes(c, cand.Scope); err != nil {
		for _, n := range names {
			out = append(out, ConstraintResult{Domain: id, Resource: n, Status: StatusUnsupported,
				Message: err.Error()})
		}
		return out
	}
	if !matches(cand.Scope) {
		for _, n := range names {
			out = append(out, ConstraintResult{Domain: id, Resource: n, Status: StatusNotAffected,
				Message: "release pods do not match the quota scopes"})
		}
		return out
	}
	missing := cand.missingForQuota(c.Hard)
	for _, n := range names {
		r := ConstraintResult{Domain: id, Resource: n}
		kind, dim, isLimit := classify(n)
		used, hasUsed := c.Used[n]
		switch {
		case slices.Contains(c.Unsynced, n):
			r.Status, r.Message = StatusUnknown, "limit is in spec.hard but not yet in status.hard; usage unknown until the quota controller syncs it"
		case kind == kindReplicaSets:
			r.Status, r.Message = StatusUnsupported, "a rollout creates ReplicaSets; ReplicaSet count quotas are not modeled"
		case kind == kindObjectCount:
			r.Status, r.Message = StatusNotAffected, "a release creates no objects of this kind"
		case kind == kindUnknown:
			r.Status, r.Message = StatusUnsupported, "quota resource is not modeled"
		case !policy.enabled(dim, isLimit):
			r.Status, r.Message = StatusSkippedByPolicy, "dimension disabled by policy"
		case !hasUsed:
			r.Status, r.Message = StatusUnknown, "quota status has no usage for this resource; admission would refuse pods"
		default:
			r.Status = StatusEvaluated
			r.Hard = c.Hard[n].DeepCopy()
			r.Used = used.DeepCopy()
			r.Headroom, r.Reserved = hr(n)
			r.Required = get(required, n)
			r.Remaining = r.Hard.DeepCopy()
			r.Remaining.Sub(r.Used)
			r.Remaining.Sub(r.Reserved)
			r.Remaining.Sub(r.Headroom)
			r.Remaining.Sub(r.Required)
			r.Fits = r.Remaining.Sign() >= 0
			if len(missing) > 0 && isValidationResource(n) {
				r.Status, r.Fits = StatusUnsupported, false
				r.Message = admissionRejectMsg + "must specify " + strings.Join(missing, ", ")
			} else if !r.Fits {
				left := withRequired(r)
				r.Message = fmt.Sprintf("needs %s, but only %s is left after %s used, %s reserved and %s protected headroom",
					r.Required.String(), left.String(), r.Used.String(), r.Reserved.String(), r.Headroom.String())
			}
		}
		out = append(out, r)
	}
	return out
}

func withRequired(r ConstraintResult) resource.Quantity {
	q := r.Remaining.DeepCopy()
	q.Add(r.Required)
	return q
}

func isValidationResource(n corev1.ResourceName) bool {
	switch n {
	case corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceRequestsCPU, corev1.ResourceRequestsMemory,
		corev1.ResourceLimitsCPU, corev1.ResourceLimitsMemory:
		return true
	}
	return false
}

// limiting returns the evaluated entry with the least remaining capacity
// relative to its hard limit. Ties break on domain, then resource.
func limiting(rs []ConstraintResult) *ConstraintRef {
	var best *ConstraintResult
	var bestRatio float64
	for i := range rs {
		r := &rs[i]
		if r.Status != StatusEvaluated {
			continue
		}
		ratio := 0.0
		if h := r.Hard.AsApproximateFloat64(); h > 0 {
			ratio = r.Remaining.AsApproximateFloat64() / h
		} else if r.Required.Sign() > 0 {
			ratio = -1e300
		}
		if best == nil || ratio < bestRatio {
			best, bestRatio = r, ratio
		}
	}
	if best == nil {
		return nil
	}
	return &ConstraintRef{Domain: best.Domain, Resource: best.Resource}
}

func decide(res *Result, cand PodCharge) {
	var insufficient, unknown, unsupported []ConstraintResult
	for _, r := range res.Constraints {
		switch {
		case r.Status == StatusEvaluated && !r.Fits:
			insufficient = append(insufficient, r)
		case r.Status == StatusUnknown:
			unknown = append(unknown, r)
		case r.Status == StatusUnsupported:
			unsupported = append(unsupported, r)
		}
	}
	for _, r := range unknown {
		res.Findings = append(res.Findings, Finding{Kind: FindingUnsupported, Code: codeQuotaStatusUnknown,
			Message: fmt.Sprintf("%s %s: %s", r.Domain, r.Resource, r.Message)})
	}
	for _, r := range unsupported {
		code, msg := codeUnsupportedResource, r.Message
		switch {
		case strings.HasPrefix(r.Message, "unsupported quota scope"), strings.HasPrefix(r.Message, "unsupported PriorityClass"):
			code = codeUnsupportedScope
		case strings.HasPrefix(r.Message, admissionRejectMsg):
			code, msg = codeMissingQuotaResource, strings.TrimPrefix(r.Message, admissionRejectMsg)
		case r.Resource == resCountReplicaSets:
			code = codeReplicaSetQuota
		}
		res.Findings = append(res.Findings, Finding{Kind: FindingUnsupported, Code: code,
			Message: fmt.Sprintf("%s %s: %s", r.Domain, r.Resource, msg)})
	}
	for _, r := range res.Constraints {
		if r.Status == StatusNotAffected && r.Message == "a release creates no objects of this kind" {
			res.Findings = append(res.Findings, Finding{Kind: FindingAssumption, Code: codeObjectCountNotUsed,
				Message: fmt.Sprintf("%s %s: assumed not created by the release", r.Domain, r.Resource)})
		}
	}

	evaluated := 0
	for _, r := range res.Constraints {
		if r.Status == StatusEvaluated {
			evaluated++
		}
	}
	rejectedByQuota := slices.ContainsFunc(unsupported, func(r ConstraintResult) bool {
		return strings.HasPrefix(r.Message, "admission would reject")
	})
	switch {
	case cand.rejected() || rejectedByQuota:
		res.Decision, res.Reason = DecisionUnsupported, ReasonAdmissionWouldReject
		res.Message = "admission would reject the new pods: " + firstAdmissionReason(res.Findings, unsupported)
	case len(insufficient) > 0:
		r := insufficient[0]
		res.Decision, res.Reason = DecisionInsufficient, ReasonInsufficientQuota
		res.Message = fmt.Sprintf("%s in %s: %s", r.Resource, r.Domain, r.Message)
		if len(insufficient) > 1 {
			res.Message += fmt.Sprintf(" (and %d more)", len(insufficient)-1)
		}
	case len(unknown) > 0:
		res.Decision, res.Reason = DecisionUnknown, ReasonQuotaStatusUnknown
		res.Message = fmt.Sprintf("%s in %s: %s", unknown[0].Resource, unknown[0].Domain, unknown[0].Message)
	case len(unsupported) > 0 || cand.unsupported():
		res.Decision, res.Reason = DecisionUnsupported, ReasonUnsupported
		if len(unsupported) > 0 {
			res.Message = fmt.Sprintf("%s in %s: %s", unsupported[0].Resource, unsupported[0].Domain, unsupported[0].Message)
		} else {
			res.Message = "the new pods cannot be modeled: " + firstOfKind(res.Findings, FindingUnsupported)
		}
	case evaluated == 0:
		res.Decision, res.Reason = DecisionFits, ReasonNoConstraints
		res.Message = "no quota constrains the release's pods in this namespace"
	default:
		res.Decision, res.Reason = DecisionFits, ReasonCapacityAvailable
		res.Message = "the release fits every quota"
		if res.Limiting != nil {
			for _, r := range res.Constraints {
				if r.Domain == res.Limiting.Domain && r.Resource == res.Limiting.Resource {
					res.Message += fmt.Sprintf("; tightest: %s in %s, %s left", r.Resource, r.Domain, r.Remaining.String())
				}
			}
		}
	}
}

func firstAdmissionReason(fs []Finding, unsupported []ConstraintResult) string {
	for _, f := range fs {
		if strings.HasPrefix(f.Code, codeAdmissionRejectPrefix) {
			return f.Message
		}
	}
	for _, r := range unsupported {
		if strings.HasPrefix(r.Message, "admission would reject") {
			return fmt.Sprintf("%s: %s", r.Domain, strings.TrimPrefix(r.Message, admissionRejectMsg))
		}
	}
	return "unknown reason"
}

func firstOfKind(fs []Finding, k FindingKind) string {
	for _, f := range fs {
		if f.Kind == k {
			return f.Message
		}
	}
	return ""
}

func standardAssumptions(rel Release) []Finding {
	fs := []Finding{
		{Kind: FindingAssumption, Code: codeQuotaOnly,
			Message: "only namespace quota is evaluated; an approval does not mean the pods will be scheduled on a node"},
		{Kind: FindingAssumption, Code: codeNoMutatingWebhooks,
			Message: "no mutating admission webhook changes pod resources"},
		{Kind: FindingAssumption, Code: codeTerminatingCharged,
			Message: "replaced pods stay charged to quota until their grace period ends, so promotion may need a full new set of pods"},
	}
	if rel.Strategy == StrategyBlueGreen {
		fs = append(fs, Finding{Kind: FindingAssumption, Code: codeRollbackInterrupted,
			Message: "rollback demand assumes pods of an interrupted promotion have terminated; otherwise up to one more set of production pods is charged"})
	}
	return fs
}

func sortedConstraints(cs []Constraint) []Constraint {
	out := slices.Clone(cs)
	slices.SortFunc(out, func(a, b Constraint) int { return strings.Compare(a.ID(), b.ID()) })
	return out
}

func sortedProtected(ws []ProtectedWorkload) []ProtectedWorkload {
	out := slices.Clone(ws)
	slices.SortFunc(out, func(a, b ProtectedWorkload) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	return out
}

var findingOrder = map[FindingKind]int{FindingInvalid: 0, FindingUnsupported: 1, FindingAssumption: 2, FindingInfo: 3}

func sortFindings(fs []Finding) {
	slices.SortStableFunc(fs, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(findingOrder[a.Kind], findingOrder[b.Kind]),
			strings.Compare(a.Code, b.Code), strings.Compare(a.Message, b.Message))
	})
}
