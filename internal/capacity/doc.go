/*
Copyright 2026 arikle-mishmipa.
*/

// Package capacity is the pure CapacityOps calculation engine.
//
// It answers one question: will a release's peak quota demand fit every
// capacity constraint that governs it, after protecting production HPA growth
// and the outstanding reservations of other releases?
//
// The engine is deterministic and side-effect free. It never calls the
// Kubernetes API, reads the clock, or touches the network: callers pass a
// normalized snapshot (Input) and get a structured Result. The same input
// always gives the same output.
//
// It models namespace quota accounting exactly as the kube-apiserver
// ResourceQuota admission plugin does (Kubernetes v1.37): pod API defaulting,
// LimitRanger defaults and validation, RuntimeClass overhead, sidecar-aware
// request/limit aggregation, quota scopes, and the "status.hard / status.used"
// fit test. It does NOT model the scheduler: an approval never means the pods
// will find a node.
//
// Constraints are platform neutral (Constraint): a Kubernetes ResourceQuota
// is one domain covering one namespace; a future OpenShift ClusterResourceQuota
// would be one domain covering several namespaces. Every domain is evaluated on
// its own; available capacity is never summed across domains.
package capacity
