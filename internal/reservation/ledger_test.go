/*
Copyright 2026 arikle-mishmipa.
*/

package reservation

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/capacity"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func rl(kv ...string) corev1.ResourceList {
	out := corev1.ResourceList{}
	for i := 0; i < len(kv); i += 2 {
		out[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return out
}

func eqList(t *testing.T, what string, got, want corev1.ResourceList) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
	for n, w := range want {
		g, ok := got[n]
		if !ok || g.Cmp(w) != 0 {
			t.Fatalf("%s: %s = %v, want %v (all: %v)", what, n, g.String(), w.String(), got)
		}
	}
}

func entry(uid, ns string, state capacityv1alpha1.ReservationState) capacityv1alpha1.LedgerReservation {
	return capacityv1alpha1.LedgerReservation{
		ID: EntryID(types.UID(uid)), State: state, PolicyUID: "pol-uid", PolicyGeneration: 1,
		Request:  capacityv1alpha1.ReservationOwner{Namespace: ns, Name: "rr-" + uid, UID: types.UID(uid)},
		Identity: capacityv1alpha1.ReleaseIdentity{Revision: "sha256:rev"},
		Strategy: capacityv1alpha1.StrategyBlueGreen,
		Peak:     rl("requests.cpu", "1"), Outstanding: rl("requests.cpu", "1"), PodCharge: rl("requests.cpu", "250m"),
	}
}

func policy(name, uid string, entries ...capacityv1alpha1.LedgerReservation) capacityv1alpha1.CapacityPolicy {
	return capacityv1alpha1.CapacityPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(uid), Generation: 1},
		Status:     capacityv1alpha1.CapacityPolicyStatus{Reservations: entries},
	}
}

func TestFindEntryAcrossPolicies(t *testing.T) {
	ps := []capacityv1alpha1.CapacityPolicy{
		policy("a", "pa", entry("u1", "ns1", capacityv1alpha1.ReservationReserved)),
		policy("b", "pb", entry("u2", "ns1", capacityv1alpha1.ReservationActive)),
	}
	loc := FindEntry(ps, "u2")
	if loc == nil || loc.Policy.Name != "b" || loc.Entry.ID != "rr-u2" {
		t.Fatalf("FindEntry(u2) = %+v", loc)
	}
	if FindEntry(ps, "u3") != nil {
		t.Fatal("FindEntry(u3) should be nil")
	}
}

func TestEngineReservationsCountEveryLedgerExceptOwn(t *testing.T) {
	scoped := entry("u3", "ns2", capacityv1alpha1.ReservationReleasing)
	scoped.PodScope = &capacityv1alpha1.ReservedPodScope{PriorityClassName: "high"}
	ps := []capacityv1alpha1.CapacityPolicy{
		policy("a", "pa", entry("u1", "ns1", capacityv1alpha1.ReservationReserved)),
		policy("b", "pb", entry("u2", "ns1", capacityv1alpha1.ReservationActive), scoped),
	}
	got := EngineReservations(ps, "u1")
	if len(got) != 2 {
		t.Fatalf("got %d reservations, want 2 (own excluded, releasing included): %+v", len(got), got)
	}
	if got[1].Scope == nil || got[1].Scope.PriorityClassName != "high" || got[0].Scope != nil {
		t.Fatalf("scope not carried over: %+v", got)
	}
	if n := ActiveInNamespace(ps, "ns1", "u1"); n != 1 {
		t.Fatalf("ActiveInNamespace(ns1 without u1) = %d, want 1", n)
	}
	if n := ActiveInNamespace(ps, "ns2", ""); n != 0 {
		t.Fatalf("a Releasing entry holds no rollout slot; got %d", n)
	}
}

func TestAuthorize(t *testing.T) {
	future := metav1.NewTime(t0.Add(time.Minute))
	past := metav1.NewTime(t0.Add(-time.Second))
	reserved := entry("u1", "ns", capacityv1alpha1.ReservationReserved)
	reserved.ExpiresAt = &future
	expired := reserved
	expired.ExpiresAt = &past
	gov := policy("a", "pol-uid", reserved)
	cases := []struct {
		name     string
		gov      *capacityv1alpha1.CapacityPolicy
		policies []capacityv1alpha1.CapacityPolicy
		uid      types.UID
		rev      string
		allowed  bool
	}{
		{"reserved and unexpired", &gov, []capacityv1alpha1.CapacityPolicy{gov}, "u1", "sha256:rev", true},
		{"no governing policy", nil, []capacityv1alpha1.CapacityPolicy{gov}, "u1", "sha256:rev", false},
		{"no entry (status alone never authorizes)", &gov, []capacityv1alpha1.CapacityPolicy{policy("a", "pol-uid")}, "u1", "sha256:rev", false},
		{"newer live revision", &gov, []capacityv1alpha1.CapacityPolicy{gov}, "u1", "sha256:other", false},
		{"unknown live revision", &gov, []capacityv1alpha1.CapacityPolicy{gov}, "u1", "", false},
		{"other request UID (recreated request)", &gov, []capacityv1alpha1.CapacityPolicy{gov}, "u9", "sha256:rev", false},
		{"expired", new(policy("a", "pol-uid", expired)), []capacityv1alpha1.CapacityPolicy{policy("a", "pol-uid", expired)}, "u1", "sha256:rev", false},
		{"active never expires", new(policy("a", "pol-uid", entry("u1", "ns", capacityv1alpha1.ReservationActive))),
			[]capacityv1alpha1.CapacityPolicy{policy("a", "pol-uid", entry("u1", "ns", capacityv1alpha1.ReservationActive))}, "u1", "sha256:rev", true},
		{"releasing", new(policy("a", "pol-uid", entry("u1", "ns", capacityv1alpha1.ReservationReleasing))),
			[]capacityv1alpha1.CapacityPolicy{policy("a", "pol-uid", entry("u1", "ns", capacityv1alpha1.ReservationReleasing))}, "u1", "sha256:rev", false},
		{"held by a non-governing policy", new(policy("b", "other")), []capacityv1alpha1.CapacityPolicy{gov, policy("b", "other")}, "u1", "sha256:rev", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Authorize(c.gov, c.policies, c.uid, c.rev, t0)
			if got.Allowed != c.allowed {
				t.Fatalf("Authorize = %+v, want allowed=%v", got, c.allowed)
			}
			if got.Reason == "" {
				t.Fatal("every answer needs a reason")
			}
		})
	}
	t.Run("policy generation changed", func(t *testing.T) {
		g := policy("a", "pol-uid", reserved)
		g.Generation = 2
		if got := Authorize(&g, []capacityv1alpha1.CapacityPolicy{g}, "u1", "sha256:rev", t0); got.Allowed {
			t.Fatalf("an entry for an older policy generation must be revalidated first: %+v", got)
		}
	})
}

func settled(n int32) WorkloadObservation {
	return WorkloadObservation{Found: true, SpecReplicas: n, Generation: 2, ObservedGeneration: 2,
		StatusReplicas: n, UpdatedReplicas: n, AvailableReplicas: n, RunsRevision: true,
		RevisionPodsCharged: n, RevisionPodsConsumed: n}
}

func TestQuiescentAndFinished(t *testing.T) {
	rolling := settled(3)
	rolling.OtherPodsCharged = 1 // an old pod is still terminating (still charged)
	stale := settled(3)
	stale.ObservedGeneration = 1
	gone := WorkloadObservation{}
	goneWithPods := WorkloadObservation{RevisionPodsCharged: 1}
	for name, c := range map[string]struct {
		w    WorkloadObservation
		want bool
	}{
		"settled": {settled(3), true}, "old pod still charged": {rolling, false},
		"generation not observed": {stale, false}, "gone": {gone, true}, "gone, pods remain": {goneWithPods, false},
	} {
		if got := c.w.Quiescent(); got != c.want {
			t.Errorf("%s: Quiescent = %v, want %v", name, got, c.want)
		}
	}

	ru := capacityv1alpha1.StrategyRollingUpdate
	if !RolloutFinished(ru, Observation{Target: settled(3)}) {
		t.Error("RollingUpdate at rest on the revision is finished")
	}
	notAll := settled(3)
	notAll.RevisionPodsConsumed = 2
	if RolloutFinished(ru, Observation{Target: notAll}) {
		t.Error("RollingUpdate with a revision pod still terminating is not finished")
	}
	bg := capacityv1alpha1.StrategyBlueGreen
	green := settled(2)
	if RolloutFinished(bg, Observation{Target: green, Baseline: new(settled(3))}) {
		t.Error("BlueGreen with Green still running is not finished (failed promotion leaves Green, E10)")
	}
	greenDown := WorkloadObservation{Found: true, RunsRevision: true}
	if !RolloutFinished(bg, Observation{Target: greenDown, Baseline: new(settled(3))}) {
		t.Error("BlueGreen with Green at zero and baseline settled is finished")
	}
	if RolloutFinished(bg, Observation{Target: greenDown, Baseline: &rolling}) {
		t.Error("BlueGreen while the baseline still rolls is not finished")
	}
}

func TestReleaseSafe(t *testing.T) {
	unclaimed := entry("u1", "ns", capacityv1alpha1.ReservationReleasing)
	claimed := unclaimed
	claimed.ClaimedAt = new(metav1.NewTime(t0))
	greenRunning := settled(2)
	greenDown := WorkloadObservation{Found: true, RunsRevision: true}
	cases := []struct {
		name string
		e    capacityv1alpha1.LedgerReservation
		o    Observation
		want bool
	}{
		{"unclaimed, no pod", unclaimed, Observation{Target: WorkloadObservation{Found: true, RunsRevision: true, SpecReplicas: 0}}, true},
		{"unclaimed, pods appeared meanwhile", unclaimed, Observation{Target: greenRunning}, false},
		{"claimed, Green still running (failed promotion)", claimed, Observation{Target: greenRunning}, false},
		{"claimed, Green terminating", claimed, Observation{Target: WorkloadObservation{Found: true, RunsRevision: true, RevisionPodsCharged: 2}}, false},
		{"claimed, Green gone, baseline settled", claimed, Observation{Target: greenDown, Baseline: new(settled(3))}, true},
		{"claimed, target deleted, orphan pods remain", claimed, Observation{Target: WorkloadObservation{RevisionPodsCharged: 1}}, false},
		{"claimed, target deleted, no pods", claimed, Observation{Target: WorkloadObservation{}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := ReleaseSafe(&c.e, c.o)
			if got != c.want || why == "" {
				t.Fatalf("ReleaseSafe = %v (%s), want %v", got, why, c.want)
			}
		})
	}
	ru := claimed
	ru.Strategy = capacityv1alpha1.StrategyRollingUpdate
	mid := settled(4)
	mid.UpdatedReplicas, mid.RevisionPodsCharged, mid.RevisionPodsConsumed, mid.OtherPodsCharged = 2, 2, 2, 2
	if ok, _ := ReleaseSafe(&ru, Observation{Target: mid}); ok {
		t.Error("a cancelled rolling update that is still rolling must keep its reservation")
	}
	if ok, _ := ReleaseSafe(&ru, Observation{Target: settled(4)}); !ok {
		t.Error("a rolling update at rest has all its demand in quota usage; release")
	}
	back := WorkloadObservation{Found: true, RunsRevision: false, SpecReplicas: 4, StatusReplicas: 4, UpdatedReplicas: 4,
		AvailableReplicas: 4, OtherPodsCharged: 4}
	if ok, _ := ReleaseSafe(&ru, Observation{Target: back}); !ok {
		t.Error("rolled back with no revision pod left: release")
	}
}

// TestAccountingThroughLifecycle is the numerical model of reserved versus
// consumed capacity (C21). One Green pod charges 250m CPU and 1 pod; Green
// starts 2 pods; production has 2 pods; NextScaleUp protects 2 more, so
// S = (2 + 2) x P. Peak = G + S = 6 pods = 1500m.
func TestAccountingThroughLifecycle(t *testing.T) {
	pod := rl("requests.cpu", "250m", "pods", "1")
	stages := []capacity.Stage{
		{Name: capacity.StageCandidate, Reserved: true, Additional: rl("requests.cpu", "500m", "pods", "2")},
		{Name: capacity.StagePromotion, Reserved: true, Additional: rl("requests.cpu", "1500m", "pods", "6")},
		{Name: capacity.StageRollback, Reserved: false, Additional: rl("requests.cpu", "9", "pods", "99")},
	}
	peak := capacity.Peak(stages)
	eqList(t, "peak (unreserved stages ignored)", peak, rl("requests.cpu", "1500m", "pods", "6"))
	e := entry("u1", "ns", capacityv1alpha1.ReservationReserved)
	e.Peak, e.PodCharge, e.AttributablePods = peak, pod, 6

	// quota hard 4 CPU; used before the release 1 CPU (production).
	hard, used := resource.MustParse("4"), resource.MustParse("1")
	steps := []struct {
		name              string
		consumedPods      int32
		usedAdded         string // what quota status.used gained from the release's pods
		wantOutstanding   string
		wantUsedPlusResvd string // used + outstanding, must stay at used0 + peak until pods go away
	}{
		{"approved, no pod yet", 0, "0", "1500m", "2500m"},
		{"1 Green pod running", 1, "250m", "1250m", "2500m"},
		{"Green complete (2 pods)", 2, "500m", "1", "2500m"},
		// RollingUpdate counts every new-template pod of the target. For BlueGreen,
		// Phase C attributes only Green's pods; promoted primary pods are counted
		// in usage and still reserved (twice, safe) until Phase D can identify them.
		{"all 6 pods of the peak attributed to the release", 6, "1500m", "0", "2500m"},
	}
	for _, s := range steps {
		out := RefreshOutstanding(&e, s.consumedPods, 0)
		eqList(t, s.name+": outstanding", out, rl("requests.cpu", s.wantOutstanding, "pods", fmt.Sprint(6-min(s.consumedPods, 6))))
		total := used.DeepCopy()
		total.Add(resource.MustParse(s.usedAdded))
		total.Add(out[corev1.ResourceRequestsCPU])
		if total.Cmp(resource.MustParse(s.wantUsedPlusResvd)) != 0 {
			t.Fatalf("%s: used+outstanding = %s, want %s (counted once, never twice or zero times)", s.name, total.String(), s.wantUsedPlusResvd)
		}
		if total.Cmp(hard) > 0 {
			t.Fatalf("%s: exceeds hard", s.name)
		}
	}
	// A terminating pod is still in usage but not consumed: counted twice (safe).
	out := RefreshOutstanding(&e, 1, 0) // 2 Green pods exist, 1 terminating
	eqList(t, "terminating pod", out, rl("requests.cpu", "1250m", "pods", "5"))
	// More consumed pods than the peak never makes outstanding negative.
	eqList(t, "floor", RefreshOutstanding(&e, 50, 0), rl("requests.cpu", "0", "pods", "0"))
	// Unplanned growth (C24): a BlueGreen plan attributes only Green's 2
	// planned pods. Green grown to 6 pods by its HPA still leaves the 4
	// promotion pods outstanding.
	e.AttributablePods = 2
	eqList(t, "unplanned Green growth", RefreshOutstanding(&e, 6, 0), rl("requests.cpu", "1", "pods", "4"))
}

func TestQueueOrder(t *testing.T) {
	mk := func(name, uid string, created time.Time, phase capacityv1alpha1.ReleasePhase) capacityv1alpha1.ReleaseRequest {
		return capacityv1alpha1.ReleaseRequest{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(uid),
			CreationTimestamp: metav1.NewTime(created)}, Status: capacityv1alpha1.ReleaseRequestStatus{Phase: phase}}
	}
	same := t0
	all := []capacityv1alpha1.ReleaseRequest{
		mk("c", "3", same, capacityv1alpha1.PhaseQueued),
		mk("b", "2", same, capacityv1alpha1.PhaseQueued),
		mk("a-old", "1", same.Add(-time.Second), capacityv1alpha1.PhaseCompleted), // terminal: not waiting
		mk("z-older", "0", same.Add(-time.Minute), capacityv1alpha1.PhaseQueued),
		mk("held", "9", same.Add(-time.Hour), capacityv1alpha1.PhaseApproved), // holds an entry
	}
	ps := []capacityv1alpha1.CapacityPolicy{policy("p", "pp", entry("9", "ns", capacityv1alpha1.ReservationReserved))}
	for _, c := range []struct {
		idx  int
		pos  int32
		head string
	}{{3, 1, "z-older"}, {1, 2, "z-older"}, {0, 3, "z-older"}} {
		pos, head := QueuePosition(&all[c.idx], all, ps)
		if pos != c.pos || head != c.head {
			t.Errorf("%s: position %d head %s, want %d %s", all[c.idx].Name, pos, head, c.pos, c.head)
		}
	}
	// A cancelled request leaves the queue.
	all[3].Spec.Cancel = true
	if pos, head := QueuePosition(&all[1], all, ps); pos != 1 || head != "b" {
		t.Errorf("after cancel: b at %d behind %s", pos, head)
	}
	// Ties on creation time and name fall back to UID.
	x, y := QueueKey{Created: same, Name: "n", UID: "a"}, QueueKey{Created: same, Name: "n", UID: "b"}
	if CompareQueueKeys(x, y) >= 0 || CompareQueueKeys(y, x) <= 0 || CompareQueueKeys(x, x) != 0 {
		t.Error("UID tie-break broken")
	}
	// Status "Approved" without an entry is still waiting.
	stale := mk("stale", "7", same, capacityv1alpha1.PhaseApproved)
	if !Waiting(&stale, ps) {
		t.Error("an approval without a ledger entry is not an approval")
	}
}

func TestRetryRecomputesAndIsBounded(t *testing.T) {
	ctx := context.Background()
	b := wait.Backoff{Steps: 4, Duration: time.Millisecond, Factor: 1}
	calls := 0
	got, err := Retry(ctx, b, func(context.Context, int) (int, error) {
		calls++
		if calls < 3 {
			return 0, ErrConflict
		}
		return calls, nil
	})
	if err != nil || got != 3 {
		t.Fatalf("Retry = %d, %v; want 3, nil", got, err)
	}
	calls = 0
	_, err = Retry(ctx, b, func(context.Context, int) (int, error) { calls++; return 0, ErrConflict })
	if !errors.Is(err, ErrConflict) || calls != 4 {
		t.Fatalf("exhausted Retry: %v after %d calls; want ErrConflict after 4", err, calls)
	}
	other := errors.New("boom")
	calls = 0
	if _, err := Retry(ctx, b, func(context.Context, int) (int, error) { calls++; return 0, other }); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("non-conflict errors are not retried: %v after %d", err, calls)
	}
}

// TestRefreshOutstandingPromoted covers R18: promoted production pods offset
// the reservation only up to AttributablePromotedPods, and not at all when the
// lifecycle is not followed (AttributablePromotedPods 0).
func TestRefreshOutstandingPromoted(t *testing.T) {
	e := capacityv1alpha1.LedgerReservation{Peak: rl("requests.cpu", "1", "pods", "4"),
		PodCharge: rl("requests.cpu", "250m", "pods", "1"), AttributablePods: 2}
	eqList(t, "direct request: promoted pods stay reserved", RefreshOutstanding(&e, 2, 2), rl("requests.cpu", "500m", "pods", "2"))
	e.AttributablePromotedPods = 2
	eqList(t, "followed lifecycle", RefreshOutstanding(&e, 2, 2), rl("requests.cpu", "0", "pods", "0"))
	eqList(t, "promoted growth beyond the plan", RefreshOutstanding(&e, 0, 5), rl("requests.cpu", "500m", "pods", "2"))
}
