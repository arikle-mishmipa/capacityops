/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
)

// matchScopes mirrors the quota pod evaluator's podMatchesScopeFunc: a pod is
// charged to a quota only if it matches every scope and every scopeSelector
// expression. It returns an error for scopes the engine does not model.
func matchScopes(c Constraint, s PodScope) (bool, error) {
	reqs := make([]corev1.ScopedResourceSelectorRequirement, 0, len(c.Scopes))
	for _, sc := range c.Scopes {
		reqs = append(reqs, corev1.ScopedResourceSelectorRequirement{ScopeName: sc, Operator: corev1.ScopeSelectorOpExists})
	}
	if c.ScopeSelector != nil {
		reqs = append(reqs, c.ScopeSelector.MatchExpressions...)
	}
	for _, r := range reqs {
		ok, err := matchScope(r, s)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchScope(r corev1.ScopedResourceSelectorRequirement, s PodScope) (bool, error) {
	switch r.ScopeName {
	case corev1.ResourceQuotaScopeTerminating:
		return s.Terminating, nil
	case corev1.ResourceQuotaScopeNotTerminating:
		return !s.Terminating, nil
	case corev1.ResourceQuotaScopeBestEffort:
		return s.BestEffort, nil
	case corev1.ResourceQuotaScopeNotBestEffort:
		return !s.BestEffort, nil
	case corev1.ResourceQuotaScopeCrossNamespacePodAffinity:
		return s.CrossNamespaceAffinity, nil
	case corev1.ResourceQuotaScopePriorityClass:
		// Label-selector semantics on a set {"PriorityClass": name} that is
		// empty when the pod has no priority class.
		has := s.PriorityClassName != ""
		switch r.Operator {
		case corev1.ScopeSelectorOpExists:
			return has, nil
		case corev1.ScopeSelectorOpDoesNotExist:
			return !has, nil
		case corev1.ScopeSelectorOpIn:
			return has && slices.Contains(r.Values, s.PriorityClassName), nil
		case corev1.ScopeSelectorOpNotIn:
			return !has || !slices.Contains(r.Values, s.PriorityClassName), nil
		}
		return false, fmt.Errorf("unsupported PriorityClass scope operator %q", r.Operator)
	}
	return false, fmt.Errorf("unsupported quota scope %q", r.ScopeName)
}

// covers reports whether the domain charges pods of namespace ns.
func (c Constraint) covers(ns string) bool { return slices.Contains(c.Namespaces, ns) }
