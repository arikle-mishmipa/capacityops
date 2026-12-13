/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ErrCallerNotVerified means the connection does not come from a running pod
// of the configured Flagger workload.
var ErrCallerNotVerified = errors.New("caller is not a verified Flagger pod")

// CallerVerifier binds a gate call to a live workload identity (D39). Flagger
// v1.45.0 webhooks carry no credentials (no headers, no client certificates),
// so the gate checks where the connection comes from: its source IP must be
// the IP of a running, non-terminating pod in Namespace that matches Selector
// and runs as ServiceAccount. Pods are read uncached on every call.
//
// This is as strong as the cluster network's protection against IP spoofing
// between pods; it is not cryptographic authentication. The NetworkPolicy in
// front of the gate is a second, independent layer.
type CallerVerifier struct {
	Reader         client.Reader
	Namespace      string
	ServiceAccount string
	Selector       labels.Selector
}

// Verify returns the verified pod's name, or an error wrapping
// ErrCallerNotVerified (or a read error, which also refuses the call).
func (v *CallerVerifier) Verify(ctx context.Context, remoteAddr string) (string, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("%w: unparsable source address %q", ErrCallerNotVerified, remoteAddr)
	}
	ip = ip.Unmap()
	var pods corev1.PodList
	if err := v.Reader.List(ctx, &pods, client.InNamespace(v.Namespace),
		client.MatchingLabelsSelector{Selector: v.Selector}); err != nil {
		return "", fmt.Errorf("list caller pods: %w", err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning || p.Spec.HostNetwork {
			continue
		}
		if p.Spec.ServiceAccountName != v.ServiceAccount {
			continue
		}
		for _, pip := range p.Status.PodIPs {
			if a, err := netip.ParseAddr(pip.IP); err == nil && a.Unmap() == ip {
				return p.Name, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %s is not a running pod of %s matching %s with service account %s",
		ErrCallerNotVerified, ip, v.Namespace, v.Selector, v.ServiceAccount)
}
