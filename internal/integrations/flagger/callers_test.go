/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func flaggerPod(name, ip, sa string, mutate func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "flagger-system",
		Labels: map[string]string{"app.kubernetes.io/name": "flagger"}},
		Spec:   corev1.PodSpec{ServiceAccountName: sa},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, PodIPs: []corev1.PodIP{{IP: ip}}}}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func verifier(pods ...*corev1.Pod) *CallerVerifier {
	b := fake.NewClientBuilder().WithScheme(scheme.Scheme)
	for _, p := range pods {
		b = b.WithObjects(p)
	}
	return &CallerVerifier{Reader: b.Build(), Namespace: "flagger-system", ServiceAccount: "flagger",
		Selector: labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": "flagger"})}
}

// E15/E16 (unit): only a running, non-terminating Flagger pod with the
// expected ServiceAccount and the connection's source IP is admitted.
func TestCallerVerifier(t *testing.T) {
	now := metav1.Now()
	v := verifier(
		flaggerPod("flagger-ok", "10.244.0.10", "flagger", nil),
		flaggerPod("flagger-v6", "fd00::10", "flagger", nil),
		flaggerPod("wrong-sa", "10.244.0.11", "default", nil),
		flaggerPod("pending", "10.244.0.12", "flagger", func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }),
		flaggerPod("terminating", "10.244.0.13", "flagger", func(p *corev1.Pod) {
			p.DeletionTimestamp, p.Finalizers = &now, []string{"test"}
		}),
		flaggerPod("host-network", "172.18.0.2", "flagger", func(p *corev1.Pod) { p.Spec.HostNetwork = true }),
	)
	for _, tc := range []struct {
		name, remote string
		ok           bool
	}{
		{"Flagger pod", "10.244.0.10:41234", true},
		{"Flagger pod over IPv6", "[fd00::10]:41234", true},
		{"IPv4-mapped address of the Flagger pod", "[::ffff:10.244.0.10]:41234", true},
		{"unrelated pod", "10.244.0.99:41234", false},
		{"pod with the Flagger label but another ServiceAccount", "10.244.0.11:1", false},
		{"Flagger pod not running", "10.244.0.12:1", false},
		{"terminating Flagger pod (its IP may be reused)", "10.244.0.13:1", false},
		{"host-network pod (node IP is shared)", "172.18.0.2:1", false},
		{"garbage", "not-an-address", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod, err := v.Verify(context.Background(), tc.remote)
			if tc.ok != (err == nil) {
				t.Fatalf("Verify(%s) = %q, %v", tc.remote, pod, err)
			}
			if !tc.ok && !errors.Is(err, ErrCallerNotVerified) {
				t.Fatalf("want ErrCallerNotVerified, got %v", err)
			}
		})
	}
	other := verifier(flaggerPod("flagger-ok", "10.244.0.10", "flagger", func(p *corev1.Pod) { p.Namespace = "evil" }))
	if _, err := other.Verify(context.Background(), "10.244.0.10:1"); err == nil {
		t.Fatal("a look-alike pod in another namespace must not verify")
	}
}

type refuseDecider struct{ called bool }

func (d *refuseDecider) Gate(context.Context, types.NamespacedName, Stage) (Verdict, error) {
	d.called = true
	return Verdict{}, errors.New("must not be reached")
}
func (d *refuseDecider) NamespaceMode(context.Context, string) (string, error) { return "", nil }

// E16 (unit): a forged call from an unverified source is refused with 403
// before its payload is even read, for every hook; nothing is evaluated.
func TestEndpointRefusesUnverifiedCallers(t *testing.T) {
	d := &refuseDecider{}
	h := NewHandler(nil, nil, d, logr.Discard(), 4)
	h.Callers = verifier(flaggerPod("flagger-ok", "10.244.0.10", "flagger", nil))
	for _, hook := range []Stage{StageRollout, StagePromotion, StageRollback} {
		req := httptest.NewRequest(http.MethodPost, "/gate/"+string(hook),
			strings.NewReader(`{"name":"podinfo","namespace":"prod","phase":"Progressing"}`))
		req.RemoteAddr = "10.244.0.99:5555"
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not a running pod") {
			t.Fatalf("%s: %d %s", hook, rec.Code, rec.Body.String())
		}
	}
	if d.called {
		t.Fatal("an unverified call reached the decider")
	}
}
