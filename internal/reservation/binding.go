/*
Copyright 2026 arikle-mishmipa.
*/

package reservation

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

// Binding is the namespace-to-policy binding read at one point in time, with
// every policy's ledger from the same LIST (one consistent snapshot of all
// ledgers).
type Binding struct {
	Namespace string
	// Policies are all CapacityPolicies, sorted by name.
	Policies []capacityv1alpha1.CapacityPolicy
	// Governing are the names of the non-deleting policies whose selector
	// matches the namespace (or whose selector is invalid: fail closed).
	Governing []string
	// Invalid names governing policies with an unparsable selector.
	Invalid []string
}

// Policy returns the single governing policy, or nil when none or several
// govern the namespace (D15: exactly one policy per namespace in the MVP).
func (b Binding) Policy() *capacityv1alpha1.CapacityPolicy {
	if len(b.Governing) != 1 || len(b.Invalid) > 0 {
		return nil
	}
	for i := range b.Policies {
		if b.Policies[i].Name == b.Governing[0] {
			return &b.Policies[i]
		}
	}
	return nil
}

// Conflict reports why the namespace has no single governing policy, or "".
func (b Binding) Conflict() string {
	switch {
	case len(b.Invalid) > 0:
		return fmt.Sprintf("CapacityPolicy %s has an invalid namespaceSelector", strings.Join(b.Invalid, ", "))
	case len(b.Governing) > 1:
		return fmt.Sprintf("namespace %s is selected by several CapacityPolicies (%s); one policy per namespace is required",
			b.Namespace, strings.Join(b.Governing, ", "))
	}
	return ""
}

// Get returns the policy with the given name from the snapshot, or nil.
func (b Binding) Get(name string) *capacityv1alpha1.CapacityPolicy {
	for i := range b.Policies {
		if b.Policies[i].Name == name {
			return &b.Policies[i]
		}
	}
	return nil
}

// Selects reports whether a policy's selector matches the namespace labels.
// An unparsable selector returns an error; callers treat it as matching.
func Selects(p *capacityv1alpha1.CapacityPolicy, nsLabels map[string]string) (bool, error) {
	sel, err := metav1.LabelSelectorAsSelector(&p.Spec.NamespaceSelector)
	if err != nil {
		return true, err
	}
	return sel.Matches(labels.Set(nsLabels)), nil
}

// ResolveBinding reads the namespace and then all policies with fresh
// (uncached, linearizable) reads. The order matters for the post-write check
// in Apply: the namespace is read before the policies.
func ResolveBinding(ctx context.Context, r client.Reader, namespace string) (Binding, error) {
	b := Binding{Namespace: namespace}
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: namespace}, &ns); err != nil {
		return b, fmt.Errorf("read namespace %s: %w", namespace, err)
	}
	var list capacityv1alpha1.CapacityPolicyList
	if err := r.List(ctx, &list); err != nil {
		return b, fmt.Errorf("list CapacityPolicies: %w", err)
	}
	b.Policies = list.Items
	slices.SortFunc(b.Policies, func(a, c capacityv1alpha1.CapacityPolicy) int { return strings.Compare(a.Name, c.Name) })
	for i := range b.Policies {
		p := &b.Policies[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		ok, err := Selects(p, ns.Labels)
		if err != nil {
			b.Invalid = append(b.Invalid, p.Name)
		}
		if ok {
			b.Governing = append(b.Governing, p.Name)
		}
	}
	return b, nil
}
