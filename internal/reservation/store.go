/*
Copyright 2026 arikle-mishmipa.
*/

package reservation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// LedgerFinalizer keeps a CapacityPolicy whose ledger holds entries from being
// deleted before those reservations are released (no silent loss of
// reservations). It is added before the first entry is written.
const LedgerFinalizer = "capacity.capacityops.io/ledger"

var (
	// ErrConflict means a compare-and-swap lost: the caller must re-read
	// everything, recompute the decision and try again. A previous decision is
	// never written again blindly.
	ErrConflict = errors.New("ledger compare-and-swap conflict")
	// ErrBindingChanged means the namespace's governing policy changed while an
	// entry was being written; the entry was withdrawn.
	ErrBindingChanged = errors.New("namespace binding changed during admission")
	// ErrLedgerFull means the policy's ledger reached MaxLedgerEntries.
	ErrLedgerFull = errors.New("reservation ledger is full")
	// ErrPolicyDeleting means the policy is being deleted and takes no new entries.
	ErrPolicyDeleting = errors.New("policy is being deleted")
)

// Op is a ledger mutation.
type Op string

// Ledger operations.
const (
	OpNone   Op = ""
	OpUpsert Op = "Upsert"
	OpRemove Op = "Remove"
)

// Mutation describes one compare-and-swap change to one policy's ledger.
type Mutation struct {
	Op Op
	// Policy is the name of the policy whose ledger changes.
	Policy string
	// Entry is the entry to insert or replace (OpUpsert).
	Entry *capacityv1alpha1.LedgerReservation
	// ID is the entry to remove (OpRemove).
	ID string
	// ValidateBinding re-reads the binding after an upsert and withdraws the
	// entry if the namespace is no longer governed by exactly this policy.
	ValidateBinding bool
}

// Hooks inject faults in tests (simulated crashes between steps). Nil in production.
type Hooks struct {
	// BeforeLedgerWrite runs after the decision and before the compare-and-swap
	// write (tests use it to make a competing write win the race).
	BeforeLedgerWrite func(ctx context.Context, m Mutation) error
	// AfterLedgerWrite runs after a successful ledger write and before anything
	// else; an error aborts the caller as if the process had stopped there.
	AfterLedgerWrite func(ctx context.Context, m Mutation) error
	// BeforeBindingValidation runs between the ledger write and the binding re-check.
	BeforeBindingValidation func(ctx context.Context, m Mutation) error
}

// Store writes the ledger with compare-and-swap.
type Store struct {
	// Reader must be uncached (the manager's API reader): decisions and the
	// post-write binding check need linearizable reads.
	Reader client.Reader
	Writer client.Client
	Hooks  Hooks
}

// DefaultBackoff bounds conflict retries: 6 attempts, 10ms doubling, jittered,
// capped at 500ms (about 1s in the worst case).
var DefaultBackoff = wait.Backoff{Steps: 6, Duration: 10 * time.Millisecond, Factor: 2, Jitter: 0.5, Cap: 500 * time.Millisecond}

// Retry runs attempt until it succeeds, fails with an error other than
// ErrConflict, or the backoff is exhausted. Every attempt must re-read its
// inputs: a retry recomputes the decision from fresh state.
func Retry[T any](ctx context.Context, b wait.Backoff, attempt func(ctx context.Context, n int) (T, error)) (T, error) {
	var zero T
	log := logf.FromContext(ctx)
	for n := 0; ; n++ {
		out, err := attempt(ctx, n)
		if !errors.Is(err, ErrConflict) {
			return out, err
		}
		if b.Steps <= 1 {
			return zero, fmt.Errorf("giving up after %d attempts: %w", n+1, err)
		}
		d := b.Step()
		log.V(1).Info("Ledger conflict, re-reading and recomputing", "attempt", n+1, "backoff", d)
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(d):
		}
	}
}

// Apply performs m on policy p, which must be the object as read for the
// decision: the write carries p's resourceVersion, so it fails with
// ErrConflict if anyone changed the policy since (compare-and-swap). It never
// uses an unconditional patch.
func (s *Store) Apply(ctx context.Context, p *capacityv1alpha1.CapacityPolicy, m Mutation) (*capacityv1alpha1.CapacityPolicy, error) {
	if m.Op == OpNone {
		return p, nil
	}
	cp := p.DeepCopy()
	switch m.Op {
	case OpUpsert:
		i := slices.IndexFunc(cp.Status.Reservations, func(e capacityv1alpha1.LedgerReservation) bool { return e.ID == m.Entry.ID })
		if i >= 0 {
			// Existing entries can still change (e.g. to Releasing) while the
			// policy is being deleted.
			cp.Status.Reservations[i] = *m.Entry.DeepCopy()
			break
		}
		if cp.DeletionTimestamp != nil {
			return nil, ErrPolicyDeleting
		}
		if !controllerutil.ContainsFinalizer(cp, LedgerFinalizer) {
			// The finalizer must exist before the first entry. Adding it
			// changes the resourceVersion, so the caller recomputes.
			controllerutil.AddFinalizer(cp, LedgerFinalizer)
			if err := s.Writer.Update(ctx, cp); err != nil {
				return nil, conflictOr(err, "add ledger finalizer")
			}
			return nil, fmt.Errorf("finalizer added: %w", ErrConflict)
		}
		if len(cp.Status.Reservations) >= capacityv1alpha1.MaxLedgerEntries {
			return nil, ErrLedgerFull
		}
		cp.Status.Reservations = append(cp.Status.Reservations, *m.Entry.DeepCopy())
	case OpRemove:
		before := len(cp.Status.Reservations)
		cp.Status.Reservations = slices.DeleteFunc(cp.Status.Reservations,
			func(e capacityv1alpha1.LedgerReservation) bool { return e.ID == m.ID })
		if len(cp.Status.Reservations) == before {
			return p, nil // idempotent: nothing to remove
		}
	default:
		return nil, fmt.Errorf("unknown ledger operation %q", m.Op)
	}
	slices.SortFunc(cp.Status.Reservations, func(a, b capacityv1alpha1.LedgerReservation) int {
		return strings.Compare(a.ID, b.ID)
	})
	cp.Status.ReservationCount = int32(len(cp.Status.Reservations))
	if s.Hooks.BeforeLedgerWrite != nil {
		if err := s.Hooks.BeforeLedgerWrite(ctx, m); err != nil {
			return nil, err
		}
	}
	if err := s.Writer.Status().Update(ctx, cp); err != nil {
		return nil, conflictOr(err, "write ledger")
	}
	logf.FromContext(ctx).Info("Ledger updated", "policy", cp.Name, "operation", string(m.Op),
		"entry", entryID(m), "resourceVersion", cp.ResourceVersion)
	if s.Hooks.AfterLedgerWrite != nil {
		if err := s.Hooks.AfterLedgerWrite(ctx, m); err != nil {
			return nil, err
		}
	}
	if m.Op == OpUpsert && m.ValidateBinding {
		if err := s.validateBinding(ctx, cp, m); err != nil {
			return nil, err
		}
	}
	return cp, nil
}

// ApplyAll performs several changes to existing entries of policy p (removals,
// and in-place updates such as marking an entry Releasing) in one
// compare-and-swap write. It never adds an entry: new entries go through Apply,
// which maintains the finalizer, the size bound and the binding check. The
// sweeper uses it so that cleaning up many entries costs one write, not one
// write per entry.
func (s *Store) ApplyAll(ctx context.Context, p *capacityv1alpha1.CapacityPolicy, muts []Mutation) (*capacityv1alpha1.CapacityPolicy, error) {
	cp := p.DeepCopy()
	changed := 0
	for _, m := range muts {
		switch m.Op {
		case OpNone:
			continue
		case OpUpsert:
			i := slices.IndexFunc(cp.Status.Reservations, func(e capacityv1alpha1.LedgerReservation) bool { return e.ID == m.Entry.ID })
			if i < 0 {
				return nil, fmt.Errorf("ApplyAll cannot add entry %s; use Apply", m.Entry.ID)
			}
			cp.Status.Reservations[i] = *m.Entry.DeepCopy()
		case OpRemove:
			before := len(cp.Status.Reservations)
			cp.Status.Reservations = slices.DeleteFunc(cp.Status.Reservations,
				func(e capacityv1alpha1.LedgerReservation) bool { return e.ID == m.ID })
			if len(cp.Status.Reservations) == before {
				continue
			}
		default:
			return nil, fmt.Errorf("unknown ledger operation %q", m.Op)
		}
		changed++
	}
	if changed == 0 {
		return p, nil
	}
	cp.Status.ReservationCount = int32(len(cp.Status.Reservations))
	for _, m := range muts {
		if s.Hooks.BeforeLedgerWrite != nil {
			if err := s.Hooks.BeforeLedgerWrite(ctx, m); err != nil {
				return nil, err
			}
		}
	}
	if err := s.Writer.Status().Update(ctx, cp); err != nil {
		return nil, conflictOr(err, "write ledger")
	}
	logf.FromContext(ctx).Info("Ledger updated", "policy", cp.Name, "operation", "Batch", "changes", changed,
		"resourceVersion", cp.ResourceVersion)
	return cp, nil
}

// validateBinding re-reads the binding after an upsert (namespace first, then
// policies). If the namespace is no longer governed by exactly the written
// policy, a concurrent admission may have used another ledger, so the entry is
// withdrawn before anything reports it as approved.
//
// Why this closes the race: a decider that books into another policy Q for the
// same namespace must have read the binding after it changed. Either this
// re-check also runs after the change (and withdraws this entry), or this entry
// was written before the change and the other decider's single LIST of all
// policies, which follows its namespace read, sees it and counts it.
func (s *Store) validateBinding(ctx context.Context, written *capacityv1alpha1.CapacityPolicy, m Mutation) error {
	if s.Hooks.BeforeBindingValidation != nil {
		if err := s.Hooks.BeforeBindingValidation(ctx, m); err != nil {
			return err
		}
	}
	b, err := ResolveBinding(ctx, s.Reader, m.Entry.Request.Namespace)
	if err != nil {
		return err // the entry stays; the request is not yet reported approved and will be re-checked
	}
	if gov := b.Policy(); gov != nil && gov.UID == written.UID {
		return nil
	}
	logf.FromContext(ctx).Info("Binding changed during admission, withdrawing the entry",
		"policy", written.Name, "entry", m.Entry.ID, "namespace", m.Entry.Request.Namespace)
	_, err = Retry(ctx, DefaultBackoff, func(ctx context.Context, _ int) (struct{}, error) {
		var fresh capacityv1alpha1.CapacityPolicy
		if err := s.Reader.Get(ctx, client.ObjectKeyFromObject(written), &fresh); err != nil {
			return struct{}{}, client.IgnoreNotFound(err)
		}
		_, err := s.Apply(ctx, &fresh, Mutation{Op: OpRemove, Policy: fresh.Name, ID: m.Entry.ID})
		return struct{}{}, err
	})
	if err != nil {
		return fmt.Errorf("withdraw entry after binding change: %w", err)
	}
	return ErrBindingChanged
}

// RemoveFinalizer drops the ledger finalizer once the ledger is empty (CAS).
func (s *Store) RemoveFinalizer(ctx context.Context, p *capacityv1alpha1.CapacityPolicy) error {
	if len(p.Status.Reservations) > 0 || !controllerutil.ContainsFinalizer(p, LedgerFinalizer) {
		return nil
	}
	cp := p.DeepCopy()
	controllerutil.RemoveFinalizer(cp, LedgerFinalizer)
	return conflictOr(s.Writer.Update(ctx, cp), "remove ledger finalizer")
}

func conflictOr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case apierrors.IsConflict(err):
		return fmt.Errorf("%s: %w", what, ErrConflict)
	default:
		return fmt.Errorf("%s: %w", what, err)
	}
}

func entryID(m Mutation) string {
	if m.Entry != nil {
		return m.Entry.ID
	}
	return m.ID
}
