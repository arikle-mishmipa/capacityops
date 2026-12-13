/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// breakGlassStatus computes the observed state of every break-glass grant
// (D40). The revision-lock admission policy honors a grant unless its status
// says Expired or Invalid, so this status is what ends a grant. It returns the
// new status list, the time until the next grant expires (0: none), and the
// events to emit.
func breakGlassStatus(grants []capacityv1alpha1.BreakGlassGrant, prev []capacityv1alpha1.BreakGlassStatus,
	now time.Time) ([]capacityv1alpha1.BreakGlassStatus, time.Duration, []sweepNote) {
	old := make(map[string]capacityv1alpha1.BreakGlassStatus, len(prev))
	for _, s := range prev {
		old[s.Name] = s
	}
	out := make([]capacityv1alpha1.BreakGlassStatus, 0, len(grants))
	var notes []sweepNote
	var next time.Duration
	seen := map[string]bool{}
	for _, g := range grants {
		seen[g.Name] = true
		digest := grantDigest(g)
		s, known := old[g.Name]
		if !known {
			s = capacityv1alpha1.BreakGlassStatus{Name: g.Name, FirstObserved: metav1.NewTime(now.Truncate(time.Second)),
				Digest: digest}
		}
		scope := g.Namespace + "/*"
		if g.Workload != "" {
			scope = g.Namespace + "/" + g.Workload
		}
		state, msg := capacityv1alpha1.BreakGlassActive, "honored until "+g.ExpiresAt.UTC().Format(time.RFC3339)
		switch {
		case known && s.Digest != digest:
			state, msg = capacityv1alpha1.BreakGlassInvalid, "the grant changed after it was observed; remove it and add a new one"
		case known && s.State != capacityv1alpha1.BreakGlassActive:
			// Expired and Invalid are final: a clock that steps back never
			// revives a grant.
			state, msg = s.State, s.Message
		case g.ExpiresAt.Sub(s.FirstObserved.Time) > capacityv1alpha1.MaxBreakGlassTTL:
			state, msg = capacityv1alpha1.BreakGlassInvalid,
				fmt.Sprintf("expiresAt is more than %s after the grant was first observed", capacityv1alpha1.MaxBreakGlassTTL)
		case !now.Before(g.ExpiresAt.Time):
			state, msg = capacityv1alpha1.BreakGlassExpired, "expired at "+g.ExpiresAt.UTC().Format(time.RFC3339)
		default:
			if d := g.ExpiresAt.Sub(now) + time.Second; next == 0 || d < next {
				next = d
			}
		}
		if !known || s.State != state {
			kind, reason := corev1.EventTypeWarning, "BreakGlassActive"
			switch state {
			case capacityv1alpha1.BreakGlassExpired:
				kind, reason = corev1.EventTypeNormal, "BreakGlassExpired"
			case capacityv1alpha1.BreakGlassInvalid:
				reason = "BreakGlassInvalid"
			}
			notes = append(notes, sweepNote{kind, reason, fmt.Sprintf("grant %s for %s requested by %s (%q): %s",
				g.Name, scope, g.RequestedBy, g.Reason, msg)})
		}
		s.State, s.Message = state, truncate(msg, 256)
		out = append(out, s)
	}
	for _, s := range prev {
		if !seen[s.Name] {
			notes = append(notes, sweepNote{corev1.EventTypeNormal, "BreakGlassRemoved",
				fmt.Sprintf("grant %s was removed", s.Name)})
		}
	}
	return out, next, notes
}

func grantDigest(g capacityv1alpha1.BreakGlassGrant) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", g.Namespace, g.Workload, g.Reason,
		g.RequestedBy, g.ExpiresAt.UTC().Format(time.RFC3339))))
	return hex.EncodeToString(sum[:16])
}
