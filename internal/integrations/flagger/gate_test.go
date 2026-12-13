/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

func TestEndedAfter(t *testing.T) {
	created := time.Date(2026, 12, 13, 12, 0, 5, 700_000_000, time.UTC)
	for _, tc := range []struct {
		name             string
		phase            string
		at               time.Time
		succeeded, ended bool
	}{
		{"previous release's Succeeded in the same second", PhaseSucceeded, created.Add(-600 * time.Millisecond), false, false},
		{"previous release's Failed", PhaseFailed, created.Add(-time.Hour), false, false},
		{"this release succeeded", PhaseSucceeded, created.Add(30 * time.Second), true, true},
		{"this release failed", PhaseFailed, created.Add(30 * time.Second), false, true},
		{"canary deleted with revert", PhaseTerminated, created.Add(30 * time.Second), false, true},
		{"still progressing", PhaseProgressing, created.Add(30 * time.Second), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Canary{Phase: tc.phase, LastTransitionTime: tc.at}
			s, e := c.EndedAfter(created)
			if s != tc.succeeded || e != tc.ended {
				t.Fatalf("got succeeded=%v ended=%v", s, e)
			}
		})
	}
	if !(&Canary{Phase: PhaseWaitingPromotion}).Started() || (&Canary{Phase: PhaseWaiting}).Started() {
		t.Fatal("Started")
	}
	if (&Canary{Phase: PhasePromoting}).Analysing() || !(&Canary{Phase: PhaseProgressing}).Analysing() {
		t.Fatal("Analysing")
	}
}

func TestReleaseName(t *testing.T) {
	a := releaseName("podinfo", "sha256:aa", "t1", "p1", 1)
	if a != releaseName("podinfo", "sha256:aa", "t1", "p1", 1) {
		t.Fatal("not deterministic")
	}
	for _, other := range []string{
		releaseName("podinfo", "sha256:bb", "t1", "p1", 1),
		releaseName("podinfo", "sha256:aa", "t2", "p1", 1),
		releaseName("podinfo", "sha256:aa", "t1", "p2", 1),
	} {
		if other == a {
			t.Fatal("revision and workload UIDs must change the name")
		}
	}
	if !strings.HasSuffix(releaseName("podinfo", "sha256:aa", "t1", "p1", 3), "-r3") {
		t.Fatal("attempt suffix")
	}
	if n := releaseName(strings.Repeat("a", 253), "sha256:aa", "t", "p", 10); len(n) > 253 {
		t.Fatalf("name too long: %d", len(n))
	}
}

func TestRetryable(t *testing.T) {
	for phase, want := range map[capacityv1alpha1.ReleasePhase]bool{
		capacityv1alpha1.PhaseCompleted: true, capacityv1alpha1.PhaseSuperseded: true, capacityv1alpha1.PhaseExpired: true,
		capacityv1alpha1.PhaseCancelled: false, capacityv1alpha1.PhaseQueued: false, capacityv1alpha1.PhaseApproved: false,
	} {
		rr := &capacityv1alpha1.ReleaseRequest{Status: capacityv1alpha1.ReleaseRequestStatus{Phase: phase}}
		if retryable(rr) != want {
			t.Fatalf("%s: want %v", phase, want)
		}
	}
	failed := &capacityv1alpha1.ReleaseRequest{Status: capacityv1alpha1.ReleaseRequestStatus{Phase: capacityv1alpha1.PhaseFailed}}
	failed.Status.ReasonCode = capacityv1alpha1.ReasonQueueTimeout
	if retryable(failed) {
		t.Fatal("a queue timeout must not be retried by the gate")
	}
	failed.Status.ReasonCode = capacityv1alpha1.ReasonCanaryFailed
	if !retryable(failed) {
		t.Fatal("a Flagger rollback may be retried")
	}
}

func TestMatchesRefusesUnderstatedRequests(t *testing.T) {
	c := &Canary{Name: "app", TargetName: "app"}
	target := &appsv1.Deployment{}
	target.Name, target.UID = "app", "t"
	primary := &appsv1.Deployment{}
	primary.Name, primary.UID = "app-primary", "p"
	rr := newRelease("x", c, target, primary, "sha256:aa", "c")
	if !matches(rr, c, target, primary, "sha256:aa") {
		t.Fatal("the gate's own request must match")
	}
	rr.Spec.Replicas = new(int32(1))
	if matches(rr, c, target, primary, "sha256:aa") {
		t.Fatal("a replicas override must not match")
	}
	rr = newRelease("x", c, target, primary, "sha256:aa", strings.Repeat("c", 500))
	if len(rr.Spec.Flagger.Checksum) != maxChecksumSize {
		t.Fatal("checksum must be truncated to the CRD limit")
	}
}

// reader returns a fixed error for every read.
type reader struct{ err error }

func (r reader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return r.err
}
func (r reader) List(context.Context, client.ObjectList, ...client.ListOption) error { return r.err }

type decider struct{}

func (decider) Gate(context.Context, types.NamespacedName, Stage) (Verdict, error) {
	return Verdict{}, nil
}
func (decider) NamespaceMode(context.Context, string) (string, error) { return "", nil }

func TestEndpoint(t *testing.T) {
	notFound := apierrors.NewNotFound(schema.GroupResource{Group: "flagger.app", Resource: "canaries"}, "app")
	noMatch := &meta.NoKindMatchError{GroupKind: CanaryGVK.GroupKind()}
	post := func(h *Handler, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}
	ok := `{"name":"app","namespace":"team","phase":"Progressing","checksum":"x"}`

	h := NewHandler(reader{err: notFound}, nil, decider{}, logr.Discard(), 1)
	w := httptest.NewRecorder()
	h.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gate/confirm-rollout", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	for _, body := range []string{"{", `{"name":"","namespace":"team"}`, `{"name":"app","namespace":"Not_A_Namespace"}`} {
		if c := post(h, "/gate/confirm-rollout", body).Code; c != http.StatusBadRequest {
			t.Fatalf("body %q: %d", body, c)
		}
	}
	if c := post(h, "/gate/confirm-rollout", ok).Code; c != http.StatusNotFound {
		t.Fatalf("missing canary: %d", c)
	}
	if c := post(h, "/gate/rollback", ok).Code; c == http.StatusOK {
		t.Fatal("the rollback hook must not abort when the canary is missing")
	}
	h = NewHandler(reader{err: noMatch}, nil, decider{}, logr.Discard(), 1)
	if c := post(h, "/gate/confirm-promotion", ok).Code; c != http.StatusServiceUnavailable {
		t.Fatalf("Flagger not installed: %d", c)
	}

	h.slots <- struct{}{} // the only slot is taken
	if c := post(h, "/gate/confirm-rollout", ok).Code; c != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", c)
	}
}
