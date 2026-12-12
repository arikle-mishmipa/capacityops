/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"slices"
	"strings"

	"gopkg.in/inf.v0"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Quota resource names that are not in corev1 as constants.
const (
	resCountPods        corev1.ResourceName = "count/pods"
	resCountReplicaSets corev1.ResourceName = "count/replicasets.apps"
)

// sortedNames returns the keys of l in lexical order.
func sortedNames(l corev1.ResourceList) []corev1.ResourceName {
	names := make([]corev1.ResourceName, 0, len(l))
	for n := range l {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func cloneList(l corev1.ResourceList) corev1.ResourceList {
	out := corev1.ResourceList{}
	for n, q := range l {
		out[n] = q.DeepCopy()
	}
	return out
}

// addInto adds src to dst.
func addInto(dst, src corev1.ResourceList) {
	for n, q := range src {
		if cur, ok := dst[n]; ok {
			cur.Add(q)
			dst[n] = cur
		} else {
			dst[n] = q.DeepCopy()
		}
	}
}

// maxInto sets dst[n] = max(dst[n], src[n]) for every n in src.
func maxInto(dst, src corev1.ResourceList) {
	for n, q := range src {
		if cur, ok := dst[n]; !ok || q.Cmp(cur) > 0 {
			dst[n] = q.DeepCopy()
		}
	}
}

// maxOf returns the per-resource maximum of a and b.
func maxOf(a, b corev1.ResourceList) corev1.ResourceList {
	out := cloneList(a)
	maxInto(out, b)
	return out
}

// scaled returns l multiplied by n (n >= 0), exactly.
func scaled(l corev1.ResourceList, n int64) corev1.ResourceList {
	out := corev1.ResourceList{}
	for name, q := range l {
		out[name] = mulQuantity(q, n)
	}
	return out
}

func mulQuantity(q resource.Quantity, n int64) resource.Quantity {
	d := q.AsDec() // AsDec converts in place; q is a copy
	prod := new(inf.Dec).Mul(d, inf.NewDec(n, 0))
	return *resource.NewDecimalQuantity(*prod, q.Format)
}

// subFloorZero returns max(0, a - b) per resource of a.
func subFloorZero(a, b corev1.ResourceList) corev1.ResourceList {
	out := corev1.ResourceList{}
	for n, q := range a {
		v := q.DeepCopy()
		if s, ok := b[n]; ok {
			v.Sub(s)
		}
		if v.Sign() < 0 {
			v = *resource.NewQuantity(0, q.Format)
		}
		out[n] = v
	}
	return out
}

func get(l corev1.ResourceList, n corev1.ResourceName) resource.Quantity {
	if q, ok := l[n]; ok {
		return q.DeepCopy()
	}
	return resource.Quantity{Format: resource.DecimalSI}
}

func one() resource.Quantity { return *resource.NewQuantity(1, resource.DecimalSI) }

// isNativeResource mirrors k8s helper.IsNativeResource.
func isNativeResource(name corev1.ResourceName) bool {
	s := string(name)
	return !strings.Contains(s, "/") || strings.Contains(s, corev1.ResourceDefaultNamespacePrefix)
}

// isExtendedResourceName mirrors k8s helper.IsExtendedResourceName.
func isExtendedResourceName(name corev1.ResourceName) bool {
	if isNativeResource(name) || strings.HasPrefix(string(name), corev1.DefaultResourceRequestsPrefix) {
		return false
	}
	return len(validation.IsQualifiedName(corev1.DefaultResourceRequestsPrefix+string(name))) == 0
}

// quotaUsage mirrors podComputeUsageHelper (pkg/quota/v1/evaluator/core/pods.go,
// Kubernetes v1.37): the quota charge of a pod or container with the given
// aggregated requests and limits. "pods" is always 1.
func quotaUsage(requests, limits corev1.ResourceList) corev1.ResourceList {
	result := corev1.ResourceList{corev1.ResourcePods: one()}
	pairs := []struct{ res, req, lim corev1.ResourceName }{
		{corev1.ResourceCPU, corev1.ResourceRequestsCPU, corev1.ResourceLimitsCPU},
		{corev1.ResourceMemory, corev1.ResourceRequestsMemory, corev1.ResourceLimitsMemory},
		{corev1.ResourceEphemeralStorage, corev1.ResourceRequestsEphemeralStorage, corev1.ResourceLimitsEphemeralStorage},
	}
	for _, p := range pairs {
		if q, ok := requests[p.res]; ok {
			result[p.res] = q.DeepCopy()
			result[p.req] = q.DeepCopy()
		}
		if q, ok := limits[p.res]; ok {
			result[p.lim] = q.DeepCopy()
		}
	}
	for name, q := range requests {
		if strings.HasPrefix(string(name), corev1.ResourceHugePagesPrefix) {
			result[name] = q.DeepCopy()
			result[corev1.ResourceName(corev1.DefaultResourceRequestsPrefix+string(name))] = q.DeepCopy()
		}
		if isExtendedResourceName(name) {
			result[corev1.ResourceName(corev1.DefaultResourceRequestsPrefix+string(name))] = q.DeepCopy()
		}
	}
	return result
}

// quotaKind classifies a quota resource name.
type quotaKind int

const (
	// kindCompute: charged by pods; evaluated.
	kindCompute quotaKind = iota
	// kindReplicaSets: rollouts create ReplicaSets; not modeled.
	kindReplicaSets
	// kindObjectCount: objects a release does not create (services, configmaps...).
	kindObjectCount
	// kindUnknown: anything else.
	kindUnknown
)

// dimension is the policy toggle a compute resource belongs to.
type dimension int

const (
	dimCPU dimension = iota
	dimMemory
	dimEphemeral
	dimPods
	dimOther // hugepages, extended resources: always evaluated
)

var computeResources = map[corev1.ResourceName]dimension{
	corev1.ResourcePods:                     dimPods,
	resCountPods:                            dimPods,
	corev1.ResourceCPU:                      dimCPU,
	corev1.ResourceRequestsCPU:              dimCPU,
	corev1.ResourceLimitsCPU:                dimCPU,
	corev1.ResourceMemory:                   dimMemory,
	corev1.ResourceRequestsMemory:           dimMemory,
	corev1.ResourceLimitsMemory:             dimMemory,
	corev1.ResourceEphemeralStorage:         dimEphemeral,
	corev1.ResourceRequestsEphemeralStorage: dimEphemeral,
	corev1.ResourceLimitsEphemeralStorage:   dimEphemeral,
}

// objectCountResources are quota resources for objects a release does not
// create. A Blue/Green or rolling release only creates pods and ReplicaSets
// once the workload exists (assumption, reported).
var objectCountResources = map[corev1.ResourceName]bool{
	corev1.ResourceServices:               true,
	corev1.ResourceServicesLoadBalancers:  true,
	corev1.ResourceServicesNodePorts:      true,
	corev1.ResourceConfigMaps:             true,
	corev1.ResourceSecrets:                true,
	corev1.ResourcePersistentVolumeClaims: true,
	corev1.ResourceRequestsStorage:        true,
	corev1.ResourceQuotas:                 true,
	corev1.ResourceReplicationControllers: true,
}

// classify returns how a quota resource is treated, its dimension, and whether
// it is a limits.* resource.
func classify(name corev1.ResourceName) (quotaKind, dimension, bool) {
	if d, ok := computeResources[name]; ok {
		return kindCompute, d, strings.HasPrefix(string(name), "limits.")
	}
	s := string(name)
	if strings.HasPrefix(s, corev1.ResourceHugePagesPrefix) || strings.HasPrefix(s, corev1.ResourceRequestsHugePagesPrefix) {
		return kindCompute, dimOther, false
	}
	if strings.HasPrefix(s, corev1.DefaultResourceRequestsPrefix) && !isNativeResource(name) {
		return kindCompute, dimOther, false // requests.<extended resource>
	}
	if name == resCountReplicaSets {
		return kindReplicaSets, dimOther, false
	}
	if objectCountResources[name] || strings.HasPrefix(s, "count/") ||
		strings.Contains(s, ".storageclass.storage.k8s.io/") {
		return kindObjectCount, dimOther, false
	}
	return kindUnknown, dimOther, false
}

func (p Policy) enabled(d dimension, limits bool) bool {
	if limits && !p.Limits {
		return false
	}
	switch d {
	case dimCPU:
		return p.CPU
	case dimMemory:
		return p.Memory
	case dimEphemeral:
		return p.EphemeralStorage
	case dimPods:
		return p.Pods
	default:
		return true
	}
}
