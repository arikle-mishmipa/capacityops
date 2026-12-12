/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestMatchScopes(t *testing.T) {
	pc := func(op corev1.ScopeSelectorOperator, vals ...string) Constraint {
		return Constraint{ScopeSelector: &corev1.ScopeSelector{MatchExpressions: []corev1.ScopedResourceSelectorRequirement{
			{ScopeName: corev1.ResourceQuotaScopePriorityClass, Operator: op, Values: vals}}}}
	}
	scoped := func(s ...corev1.ResourceQuotaScope) Constraint { return Constraint{Scopes: s} }
	high := PodScope{PriorityClassName: "high"}
	none := PodScope{}
	cases := []struct {
		name    string
		c       Constraint
		s       PodScope
		want    bool
		wantErr bool
	}{
		{"no scopes matches everything", Constraint{}, none, true, false},
		{"PriorityClass In matches", pc(corev1.ScopeSelectorOpIn, "high", "mid"), high, true, false},
		{"PriorityClass In without class", pc(corev1.ScopeSelectorOpIn, "high"), none, false, false},
		{"PriorityClass NotIn other class", pc(corev1.ScopeSelectorOpNotIn, "low"), high, true, false},
		{"PriorityClass NotIn without class matches", pc(corev1.ScopeSelectorOpNotIn, "low"), none, true, false},
		{"PriorityClass NotIn same class", pc(corev1.ScopeSelectorOpNotIn, "high"), high, false, false},
		{"PriorityClass Exists", pc(corev1.ScopeSelectorOpExists), high, true, false},
		{"PriorityClass Exists without class", pc(corev1.ScopeSelectorOpExists), none, false, false},
		{"PriorityClass DoesNotExist", pc(corev1.ScopeSelectorOpDoesNotExist), none, true, false},
		{"PriorityClass bad operator", pc("Gt", "1"), high, false, true},
		{"BestEffort", scoped(corev1.ResourceQuotaScopeBestEffort), PodScope{BestEffort: true}, true, false},
		{"NotBestEffort", scoped(corev1.ResourceQuotaScopeNotBestEffort), PodScope{BestEffort: true}, false, false},
		{"Terminating", scoped(corev1.ResourceQuotaScopeTerminating), none, false, false},
		{"NotTerminating", scoped(corev1.ResourceQuotaScopeNotTerminating), none, true, false},
		{"CrossNamespacePodAffinity", scoped(corev1.ResourceQuotaScopeCrossNamespacePodAffinity),
			PodScope{CrossNamespaceAffinity: true}, true, false},
		{"all scopes must match", scoped(corev1.ResourceQuotaScopeNotTerminating, corev1.ResourceQuotaScopeBestEffort),
			none, false, false},
		{"unknown scope is an error", scoped("VolumeAttributesClass"), none, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := matchScopes(tc.c, tc.s)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("match = %v, want %v", got, tc.want)
			}
		})
	}
}
