/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import corev1 "k8s.io/api/core/v1"

// Peak returns the largest additional charge over the reserved stages, per
// resource. It is what an approval reserves before any pod of the release exists.
func Peak(stages []Stage) corev1.ResourceList {
	peak := corev1.ResourceList{}
	for _, s := range stages {
		if s.Reserved {
			maxInto(peak, s.Additional)
		}
	}
	return peak
}

// Outstanding returns max(0, peak - pods x perPod) per resource of peak: the
// part of a reservation that is not yet in quota usage because the release's
// pods do not exist yet. Pods of the release that exist are already counted in
// ResourceQuota status.used, so subtracting them avoids double counting.
// Callers count only charged, non-terminating pods (CountsAsConsumed), so a
// terminating pod is counted in usage and still reserved: twice, never zero times.
func Outstanding(peak, perPod corev1.ResourceList, pods int32) corev1.ResourceList {
	return subFloorZero(peak, scaled(perPod, int64(max(pods, 0))))
}

// AttributablePods returns how many existing pods of the release may offset
// its reservation: only the pods the plan itself creates.
//   - candidate: BlueGreen Green pods up to Green's planned replicas N_g. Green
//     pods beyond that (e.g. grown by Green's HPA) are unplanned: they are in
//     quota usage but do not cover the promotion that is still to come.
//   - promoted: new-template production pods up to N_p + h (BlueGreen
//     promotion or RollingUpdate).
func AttributablePods(rel Release, baselineExtra int32) (candidate, promoted int32) {
	if rel.Strategy == StrategyBlueGreen {
		candidate = rel.CandidateReplicas
	}
	return candidate, rel.BaselineReplicas + baselineExtra
}
