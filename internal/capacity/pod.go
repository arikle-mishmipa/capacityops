/*
Copyright 2026 arikle-mishmipa.
*/

package capacity

import (
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// PodCharge is what admission would charge for one pod created from a template.
type PodCharge struct {
	// Requests and Limits are aggregated pod values, including overhead.
	Requests corev1.ResourceList
	Limits   corev1.ResourceList
	// Usage is the quota charge by quota resource name (pods, count/pods, cpu,
	// requests.cpu, limits.cpu, ...).
	Usage corev1.ResourceList
	Scope PodScope
	// Findings are reasons the pod cannot be modeled (Unsupported) or would be
	// rejected by admission (Invalid with code AdmissionWouldReject*).
	Findings []Finding

	// containers keeps every container's resources after defaulting, for the
	// quota "must specify" constraint.
	containers []containerResources
}

type containerResources struct {
	name     string
	requests corev1.ResourceList
	limits   corev1.ResourceList
}

// rejected reports whether admission would refuse the pod.
func (c PodCharge) rejected() bool {
	for _, f := range c.Findings {
		if strings.HasPrefix(f.Code, codeAdmissionRejectPrefix) {
			return true
		}
	}
	return false
}

// unsupported reports whether the pod cannot be modeled reliably.
func (c PodCharge) unsupported() bool {
	for _, f := range c.Findings {
		if f.Kind == FindingUnsupported {
			return true
		}
	}
	return false
}

// Finding codes.
const (
	codeAdmissionRejectPrefix = "AdmissionWouldReject"
	codeRequestAboveLimit     = "AdmissionWouldRejectRequestAboveLimit"
	codeLimitRange            = "AdmissionWouldRejectLimitRange"
	codeRuntimeClassMissing   = "AdmissionWouldRejectRuntimeClass"
	codeMissingQuotaResource  = "AdmissionWouldRejectMissingResource"
	codePodLevelResources     = "PodLevelResources"
	codeDRA                   = "DynamicResourceAllocation"
	codeAmbiguousLimitRange   = "AmbiguousLimitRangeDefaults"
	codeExplicitOverhead      = "ExplicitPodOverhead"
)

// ChargePod computes what quota admission would charge for one pod created
// from tmpl in a namespace with the given LimitRanges and RuntimeClasses. It
// mirrors, in order: pod API defaulting (requests default to limits),
// LimitRanger defaulting and validation, RuntimeClass overhead, and the quota
// pod evaluator (Kubernetes v1.37).
func ChargePod(tmpl corev1.PodTemplateSpec, limitRanges []corev1.LimitRange,
	runtimeClasses map[string]corev1.ResourceList) PodCharge {
	spec := tmpl.Spec.DeepCopy()
	var out PodCharge

	if spec.Resources != nil && (len(spec.Resources.Requests) > 0 || len(spec.Resources.Limits) > 0) {
		out.Findings = append(out.Findings, Finding{Kind: FindingUnsupported, Code: codePodLevelResources,
			Message: "pod-level resources (spec.resources) are not modeled"})
	}
	if len(spec.ResourceClaims) > 0 || containersUseClaims(spec) {
		out.Findings = append(out.Findings, Finding{Kind: FindingUnsupported, Code: codeDRA,
			Message: "dynamic resource allocation (resourceClaims) is not modeled"})
	}

	// 1. Pod API defaulting: a container with a limit but no request gets request = limit.
	forEachContainer(spec, func(c *corev1.Container) {
		for n, q := range c.Resources.Limits {
			if c.Resources.Requests == nil {
				c.Resources.Requests = corev1.ResourceList{}
			}
			if _, ok := c.Resources.Requests[n]; !ok {
				c.Resources.Requests[n] = q.DeepCopy()
			}
		}
	})

	// 2. LimitRanger defaults, then 3. LimitRanger validation.
	lrs := sortedLimitRanges(limitRanges)
	out.Findings = append(out.Findings, applyLimitRangeDefaults(spec, lrs)...)
	forEachContainer(spec, func(c *corev1.Container) {
		for n, req := range c.Resources.Requests {
			if lim, ok := c.Resources.Limits[n]; ok && req.Cmp(lim) > 0 {
				out.Findings = append(out.Findings, Finding{Kind: FindingInvalid, Code: codeRequestAboveLimit,
					Message: fmt.Sprintf("container %q: %s request %s exceeds limit %s after defaulting",
						c.Name, n, req.String(), lim.String())})
			}
		}
	})
	out.Findings = append(out.Findings, validateLimitRanges(spec, lrs)...)

	// 4. RuntimeClass overhead (set by the RuntimeClass admission plugin).
	var overhead corev1.ResourceList
	if spec.RuntimeClassName != nil && *spec.RuntimeClassName != "" {
		oh, ok := runtimeClasses[*spec.RuntimeClassName]
		if !ok {
			out.Findings = append(out.Findings, Finding{Kind: FindingInvalid, Code: codeRuntimeClassMissing,
				Message: fmt.Sprintf("RuntimeClass %q not found; admission would reject the pod", *spec.RuntimeClassName)})
		}
		overhead = oh
	} else if len(spec.Overhead) > 0 {
		out.Findings = append(out.Findings, Finding{Kind: FindingUnsupported, Code: codeExplicitOverhead,
			Message: "pod overhead set without a RuntimeClass is not modeled"})
	}

	// 5. Aggregation (sidecar-aware) and quota charge.
	out.Requests = aggregate(spec, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Requests })
	out.Limits = aggregate(spec, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Limits })
	addInto(out.Requests, overhead)
	for n, q := range overhead { // overhead is added to non-zero limits only
		if l, ok := out.Limits[n]; ok && !l.IsZero() {
			l.Add(q)
			out.Limits[n] = l
		}
	}
	out.Usage = quotaUsage(out.Requests, out.Limits)
	out.Usage[resCountPods] = one()

	forEachContainer(spec, func(c *corev1.Container) {
		out.containers = append(out.containers, containerResources{
			name: c.Name, requests: cloneList(c.Resources.Requests), limits: cloneList(c.Resources.Limits)})
	})
	out.Scope = podScope(spec)
	return out
}

func containersUseClaims(spec *corev1.PodSpec) bool {
	used := false
	forEachContainer(spec, func(c *corev1.Container) {
		if len(c.Resources.Claims) > 0 {
			used = true
		}
	})
	return used
}

func forEachContainer(spec *corev1.PodSpec, fn func(*corev1.Container)) {
	for i := range spec.Containers {
		fn(&spec.Containers[i])
	}
	for i := range spec.InitContainers {
		fn(&spec.InitContainers[i])
	}
}

func isRestartable(c *corev1.Container) bool {
	return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
}

// aggregate mirrors aggregateContainerResourcesByFn (component-helpers v0.37):
//
//	pod = max( sum(containers) + sum(sidecars), max_i( init_i + sum(sidecars before i) ) )
//
// where a sidecar is a restartable init container; for a sidecar at position
// i the init term is the cumulative sum of sidecars up to and including i.
func aggregate(spec *corev1.PodSpec, get func(*corev1.Container) corev1.ResourceList) corev1.ResourceList {
	result := corev1.ResourceList{}
	for i := range spec.Containers {
		addInto(result, get(&spec.Containers[i]))
	}
	sidecars := corev1.ResourceList{}
	initPeak := corev1.ResourceList{}
	for i := range spec.InitContainers {
		c := &spec.InitContainers[i]
		var term corev1.ResourceList
		if isRestartable(c) {
			addInto(result, get(c))
			addInto(sidecars, get(c))
			term = sidecars
		} else {
			term = cloneList(get(c))
			addInto(term, sidecars)
		}
		maxInto(initPeak, term)
	}
	maxInto(result, initPeak)
	return result
}

// podScope mirrors the quota scope attributes of a pod.
func podScope(spec *corev1.PodSpec) PodScope {
	s := PodScope{PriorityClassName: spec.PriorityClassName}
	s.Terminating = spec.ActiveDeadlineSeconds != nil && *spec.ActiveDeadlineSeconds >= 0
	s.BestEffort = true
	forEachContainer(spec, func(c *corev1.Container) {
		for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			if q, ok := c.Resources.Requests[n]; ok && q.Sign() > 0 {
				s.BestEffort = false
			}
			if q, ok := c.Resources.Limits[n]; ok && q.Sign() > 0 {
				s.BestEffort = false
			}
		}
	})
	s.CrossNamespaceAffinity = usesCrossNamespaceAffinity(spec.Affinity)
	return s
}

func usesCrossNamespaceAffinity(a *corev1.Affinity) bool {
	if a == nil {
		return false
	}
	cross := func(t corev1.PodAffinityTerm) bool { return len(t.Namespaces) > 0 || t.NamespaceSelector != nil }
	check := func(req []corev1.PodAffinityTerm, pref []corev1.WeightedPodAffinityTerm) bool {
		return slices.ContainsFunc(req, cross) ||
			slices.ContainsFunc(pref, func(w corev1.WeightedPodAffinityTerm) bool { return cross(w.PodAffinityTerm) })
	}
	if a.PodAffinity != nil && check(a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution,
		a.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution) {
		return true
	}
	return a.PodAntiAffinity != nil && check(a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution,
		a.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
}

func sortedLimitRanges(in []corev1.LimitRange) []corev1.LimitRange {
	out := make([]corev1.LimitRange, len(in))
	for i := range in {
		out[i] = *in[i].DeepCopy()
		for j := range out[i].Spec.Limits {
			defaultLimitRangeItem(&out[i].Spec.Limits[j])
		}
	}
	slices.SortFunc(out, func(a, b corev1.LimitRange) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// defaultLimitRangeItem mirrors SetDefaults_LimitRangeItem. Objects read from
// the API are already defaulted; applying it again is a no-op.
func defaultLimitRangeItem(item *corev1.LimitRangeItem) {
	if item.Type != corev1.LimitTypeContainer {
		return
	}
	if item.Default == nil {
		item.Default = corev1.ResourceList{}
	}
	if item.DefaultRequest == nil {
		item.DefaultRequest = corev1.ResourceList{}
	}
	for k, v := range item.Max {
		if _, ok := item.Default[k]; !ok {
			item.Default[k] = v.DeepCopy()
		}
	}
	for k, v := range item.Default {
		if _, ok := item.DefaultRequest[k]; !ok {
			item.DefaultRequest[k] = v.DeepCopy()
		}
	}
	for k, v := range item.Min {
		if _, ok := item.DefaultRequest[k]; !ok {
			item.DefaultRequest[k] = v.DeepCopy()
		}
	}
}

// applyLimitRangeDefaults mirrors the LimitRanger mutating admission: each
// LimitRange fills only values a container does not have yet. Within one
// LimitRange the last Container item wins. Between LimitRanges the plugin's
// order is not defined, so conflicting defaults are Unsupported.
func applyLimitRangeDefaults(spec *corev1.PodSpec, lrs []corev1.LimitRange) []Finding {
	type defaults struct{ req, lim corev1.ResourceList }
	all := make([]defaults, 0, len(lrs))
	for i := range lrs {
		d := defaults{req: corev1.ResourceList{}, lim: corev1.ResourceList{}}
		for _, item := range lrs[i].Spec.Limits {
			if item.Type != corev1.LimitTypeContainer {
				continue
			}
			for k, v := range item.DefaultRequest {
				d.req[k] = v.DeepCopy()
			}
			for k, v := range item.Default {
				d.lim[k] = v.DeepCopy()
			}
		}
		all = append(all, d)
	}
	var findings []Finding
	conflict := func(kind string, pick func(defaults) corev1.ResourceList) {
		seen := corev1.ResourceList{}
		for _, d := range all {
			for _, n := range sortedNames(pick(d)) {
				v := pick(d)[n]
				if prev, ok := seen[n]; ok && prev.Cmp(v) != 0 {
					findings = append(findings, Finding{Kind: FindingUnsupported, Code: codeAmbiguousLimitRange,
						Message: fmt.Sprintf("several LimitRanges set different default %s for %s; admission order is undefined",
							kind, n)})
				}
				seen[n] = v
			}
		}
	}
	conflict("request", func(d defaults) corev1.ResourceList { return d.req })
	conflict("limit", func(d defaults) corev1.ResourceList { return d.lim })

	for _, d := range all {
		forEachContainer(spec, func(c *corev1.Container) {
			if c.Resources.Limits == nil {
				c.Resources.Limits = corev1.ResourceList{}
			}
			if c.Resources.Requests == nil {
				c.Resources.Requests = corev1.ResourceList{}
			}
			for k, v := range d.lim {
				if _, ok := c.Resources.Limits[k]; !ok {
					c.Resources.Limits[k] = v.DeepCopy()
				}
			}
			for k, v := range d.req {
				if _, ok := c.Resources.Requests[k]; !ok {
					c.Resources.Requests[k] = v.DeepCopy()
				}
			}
		})
	}
	return findings
}

// validateLimitRanges mirrors PodValidateLimitFunc (Container and Pod items).
func validateLimitRanges(spec *corev1.PodSpec, lrs []corev1.LimitRange) []Finding {
	var findings []Finding
	reject := func(msg string) {
		findings = append(findings, Finding{Kind: FindingInvalid, Code: codeLimitRange, Message: msg})
	}
	check := func(scope, lrName string, item corev1.LimitRangeItem, req, lim corev1.ResourceList) {
		for _, k := range sortedNames(item.Min) {
			if msg := minViolation(k, item.Min[k], req, lim); msg != "" {
				reject(fmt.Sprintf("LimitRange %s: %s: %s", lrName, scope, msg))
			}
		}
		for _, k := range sortedNames(item.Max) {
			if msg := maxViolation(k, item.Max[k], req, lim); msg != "" {
				reject(fmt.Sprintf("LimitRange %s: %s: %s", lrName, scope, msg))
			}
		}
		for _, k := range sortedNames(item.MaxLimitRequestRatio) {
			if msg := ratioViolation(k, item.MaxLimitRequestRatio[k], req, lim); msg != "" {
				reject(fmt.Sprintf("LimitRange %s: %s: %s", lrName, scope, msg))
			}
		}
	}
	for i := range lrs {
		for _, item := range lrs[i].Spec.Limits {
			switch item.Type {
			case corev1.LimitTypeContainer:
				forEachContainer(spec, func(c *corev1.Container) {
					check("container "+c.Name, lrs[i].Name, item, c.Resources.Requests, c.Resources.Limits)
				})
			case corev1.LimitTypePod:
				// LimitRanger aggregates without overhead.
				req := aggregate(spec, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Requests })
				lim := aggregate(spec, func(c *corev1.Container) corev1.ResourceList { return c.Resources.Limits })
				check("pod", lrs[i].Name, item, req, lim)
			}
		}
	}
	return findings
}

// comparable values mirror requestLimitEnforcedValues: milli precision when it
// cannot overflow.
func enforcedValues(req, lim, enforced resource.Quantity) (int64, int64, int64) {
	r, l, e := req.Value(), lim.Value(), enforced.Value()
	if r <= resource.MaxMilliValue && l <= resource.MaxMilliValue && e <= resource.MaxMilliValue {
		return req.MilliValue(), lim.MilliValue(), enforced.MilliValue()
	}
	return r, l, e
}

func minViolation(k corev1.ResourceName, enforced resource.Quantity, req, lim corev1.ResourceList) string {
	r, rok := req[k]
	l, lok := lim[k]
	rv, lv, ev := enforcedValues(r, l, enforced)
	switch {
	case !rok:
		return fmt.Sprintf("minimum %s is %s, no request is specified", k, enforced.String())
	case rv < ev:
		return fmt.Sprintf("minimum %s is %s, request is %s", k, enforced.String(), r.String())
	case lok && lv < ev:
		return fmt.Sprintf("minimum %s is %s, limit is %s", k, enforced.String(), l.String())
	}
	return ""
}

func maxViolation(k corev1.ResourceName, enforced resource.Quantity, req, lim corev1.ResourceList) string {
	r, rok := req[k]
	l, lok := lim[k]
	rv, lv, ev := enforcedValues(r, l, enforced)
	switch {
	case !lok:
		return fmt.Sprintf("maximum %s is %s, no limit is specified", k, enforced.String())
	case lv > ev:
		return fmt.Sprintf("maximum %s is %s, limit is %s", k, enforced.String(), l.String())
	case rok && rv > ev:
		return fmt.Sprintf("maximum %s is %s, request is %s", k, enforced.String(), r.String())
	}
	return ""
}

func ratioViolation(k corev1.ResourceName, enforced resource.Quantity, req, lim corev1.ResourceList) string {
	r, rok := req[k]
	l, lok := lim[k]
	rv, lv, _ := enforcedValues(r, l, enforced)
	if !rok || rv == 0 {
		return fmt.Sprintf("%s limit/request ratio is limited to %s, but no request is specified or it is 0", k, enforced.String())
	}
	if !lok || lv == 0 {
		return fmt.Sprintf("%s limit/request ratio is limited to %s, but no limit is specified or it is 0", k, enforced.String())
	}
	observed := float64(lv) / float64(rv)
	maxRatio := float64(enforced.Value())
	if enforced.Value() <= resource.MaxMilliValue {
		observed *= 1000
		maxRatio = float64(enforced.MilliValue())
	}
	if observed > maxRatio {
		return fmt.Sprintf("%s limit/request ratio is limited to %s", k, enforced.String())
	}
	return ""
}

// missingForQuota mirrors the quota pod evaluator's Constraints check: when a
// quota tracks cpu or memory (requests or limits), every container and init
// container must set that value, or admission rejects the pod.
func (c PodCharge) missingForQuota(hard corev1.ResourceList) []string {
	validation := []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceRequestsCPU,
		corev1.ResourceRequestsMemory, corev1.ResourceLimitsCPU, corev1.ResourceLimitsMemory}
	var required []corev1.ResourceName
	for _, n := range validation {
		if _, ok := hard[n]; ok {
			required = append(required, n)
		}
	}
	var missing []string
	for _, ctr := range c.containers {
		have := quotaUsage(ctr.requests, ctr.limits)
		for _, n := range required {
			if _, ok := have[n]; !ok {
				missing = append(missing, fmt.Sprintf("%s for container %q", n, ctr.name))
			}
		}
	}
	slices.Sort(missing)
	return missing
}

// PodCharged mirrors QuotaV1Pod: whether an existing pod is still charged to
// compute quota at time now. Terminal pods are not; a deleted pod stays
// charged until its deletion timestamp plus grace period has passed. (count/pods
// charges every pod object regardless.)
func PodCharged(pod *corev1.Pod, now time.Time) bool {
	if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
		return false
	}
	if pod.DeletionTimestamp != nil && pod.DeletionGracePeriodSeconds != nil {
		grace := time.Duration(*pod.DeletionGracePeriodSeconds) * time.Second
		if now.After(pod.DeletionTimestamp.Add(grace)) {
			return false
		}
	}
	return true
}

// CountsAsConsumed reports whether an existing pod of a release counts towards
// the release's consumed demand: it must be charged and not terminating. A
// terminating pod is still charged but is being replaced, so it must not reduce
// the outstanding reservation (R3: when in doubt, count twice, never zero times).
func CountsAsConsumed(pod *corev1.Pod, now time.Time) bool {
	return pod.DeletionTimestamp == nil && PodCharged(pod, now)
}
