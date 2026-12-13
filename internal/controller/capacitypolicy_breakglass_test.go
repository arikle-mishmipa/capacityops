/*
Copyright 2026 arikle-mishmipa.
*/

package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// E19 (unit): grant states are Active until expiresAt, then Expired for good;
// a grant asking for more than 24h, or edited after it was observed, is Invalid.
func TestBreakGlassStatus(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	g := capacityv1alpha1.BreakGlassGrant{Name: "inc-1", Namespace: "prod", Workload: "api",
		Reason: "INC-1: hotfix", RequestedBy: "bob", ExpiresAt: metav1.NewTime(t0.Add(2 * time.Hour))}
	long := g
	long.Name, long.ExpiresAt = "too-long", metav1.NewTime(t0.Add(25*time.Hour))

	st, due, notes := breakGlassStatus([]capacityv1alpha1.BreakGlassGrant{g, long}, nil, t0)
	if len(st) != 2 || st[0].State != capacityv1alpha1.BreakGlassActive || st[1].State != capacityv1alpha1.BreakGlassInvalid {
		t.Fatalf("first observation: %+v", st)
	}
	if due != 2*time.Hour+time.Second || len(notes) != 2 {
		t.Fatalf("due %s, notes %v", due, notes)
	}

	st2, _, notes := breakGlassStatus([]capacityv1alpha1.BreakGlassGrant{g, long}, st, t0.Add(time.Hour))
	if st2[0].State != capacityv1alpha1.BreakGlassActive || !st2[0].FirstObserved.Equal(&st[0].FirstObserved) || len(notes) != 0 {
		t.Fatalf("unchanged grants must not change: %+v %v", st2, notes)
	}

	st3, due, notes := breakGlassStatus([]capacityv1alpha1.BreakGlassGrant{g}, st2, t0.Add(2*time.Hour))
	if len(st3) != 1 || st3[0].State != capacityv1alpha1.BreakGlassExpired || due != 0 {
		t.Fatalf("expiry: %+v due %s", st3, due)
	}
	if len(notes) != 2 || notes[0].reason != "BreakGlassExpired" || notes[1].reason != "BreakGlassRemoved" {
		t.Fatalf("notes %v", notes)
	}

	st4, _, _ := breakGlassStatus([]capacityv1alpha1.BreakGlassGrant{g}, st3, t0) // the clock stepped back
	if st4[0].State != capacityv1alpha1.BreakGlassExpired {
		t.Fatalf("an expired grant must stay expired: %+v", st4)
	}

	edited := g
	edited.ExpiresAt = metav1.NewTime(t0.Add(3 * time.Hour))
	st5, _, _ := breakGlassStatus([]capacityv1alpha1.BreakGlassGrant{edited}, st2[:1], t0.Add(time.Hour))
	if st5[0].State != capacityv1alpha1.BreakGlassInvalid {
		t.Fatalf("an edited grant must be Invalid: %+v", st5)
	}
}
