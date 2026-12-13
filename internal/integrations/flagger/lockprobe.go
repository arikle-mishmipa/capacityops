/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

const (
	// LockProbeAnnotation names the target Deployment a lock probe asks about.
	LockProbeAnnotation = "capacityops.io/lock-probe"
	// lockConfirmed is the revision-lock policy's refusal message for a probe
	// whose target is locked (charts/capacityops/templates/admission.yaml).
	lockConfirmed = "capacityops-lock-confirmed"
)

// ErrLockNotConfirmed means the API server did not (yet) enforce the
// revision lock for the target.
var ErrLockNotConfirmed = errors.New("the revision lock is not in force for the target yet")

// LockProber confirms that the API server enforces the revision lock for a
// target before the gate lets Flagger proceed (D37). It sends a dry-run
// create of a ReleaseRequest annotated with the target's name; the
// revision-lock admission policy refuses exactly that request when a ledger
// entry for the target is visible to it. Nothing is stored. The policy reads
// the ledger through the API server's parameter informer, so a ledger write
// can take a moment to become visible: the probe retries briefly.
//
// The confirmation comes from the API server instance that served the probe.
// With several API server instances another one may lag for a moment (R31).
type LockProber struct {
	Writer   client.Writer
	Attempts int
	Interval time.Duration
}

// Confirm returns nil once the lock for ns/target is confirmed.
func (p *LockProber) Confirm(ctx context.Context, ns, target string) error {
	attempts, interval := max(p.Attempts, 1), p.Interval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	for i := range attempts {
		probe := &capacityv1alpha1.ReleaseRequest{
			ObjectMeta: metav1.ObjectMeta{GenerateName: "capacityops-lock-probe-", Namespace: ns,
				Annotations: map[string]string{LockProbeAnnotation: target}},
			Spec: capacityv1alpha1.ReleaseRequestSpec{Target: capacityv1alpha1.WorkloadReference{Name: target}},
		}
		err := p.Writer.Create(ctx, probe, client.DryRunAll)
		switch {
		case err != nil && apierrors.IsForbidden(err) && strings.Contains(err.Error(), lockConfirmed):
			return nil
		case err != nil:
			return fmt.Errorf("lock probe for %s/%s: %w", ns, target, err)
		}
		if i < attempts-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(interval):
			}
		}
	}
	return fmt.Errorf("%s/%s: %w", ns, target, ErrLockNotConfirmed)
}
