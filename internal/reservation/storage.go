/*
Copyright 2026 arikle-mishmipa.
*/

package reservation

import (
	"context"
	"fmt"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/arikle-mishmipa/capacityops/internal/capacity"
	"github.com/arikle-mishmipa/capacityops/internal/storage"
)

// maxAliasNamespaces bounds the other namespaces read because one of their
// volumes is the same storage as the release's (a shared CSI volume).
const maxAliasNamespaces = 8

// LoadStorage reads, with fresh read-only calls, what the storage preflight
// needs for the release's new template (architecture §5.10): the namespace's
// claims and pods, every PersistentVolume and StorageClass, and the claims and
// pods of other namespaces whose volumes are the same underlying storage. A
// template without claims needs no read at all.
//
// candidate and promotion are the new-template pods of the first stage and
// the extra ones during promotion (storage.Input).
func LoadStorage(ctx context.Context, r client.Reader, s *Snapshot, candidate, promotion int32) (storage.Input, error) {
	ns := s.Target.Namespace
	in := storage.Input{Namespace: ns, Template: *s.Target.Spec.Template.DeepCopy(),
		CandidateReplicas: candidate, PromotionReplicas: promotion}
	if !storage.NeedsLookup(&in.Template.Spec) {
		return in, nil
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &pvcs, client.InNamespace(ns)); err != nil {
		return in, fmt.Errorf("list PersistentVolumeClaims: %w", err)
	}
	var pvs corev1.PersistentVolumeList
	if err := r.List(ctx, &pvs); err != nil {
		return in, fmt.Errorf("list PersistentVolumes: %w", err)
	}
	var classes storagev1.StorageClassList
	if err := r.List(ctx, &classes); err != nil {
		return in, fmt.Errorf("list StorageClasses: %w", err)
	}
	in.Claims, in.Volumes, in.Classes = pvcs.Items, pvs.Items, classes.Items

	// Namespaces whose volumes alias the release's storage.
	ids := map[string]bool{}
	byName := map[string]*corev1.PersistentVolume{}
	for i := range pvs.Items {
		byName[pvs.Items[i].Name] = &pvs.Items[i]
	}
	for _, v := range in.Template.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		for i := range pvcs.Items {
			c := &pvcs.Items[i]
			if c.Name == v.PersistentVolumeClaim.ClaimName && c.Spec.VolumeName != "" && byName[c.Spec.VolumeName] != nil {
				if id := storage.IdentityOf(byName[c.Spec.VolumeName]); id != "" {
					ids[id] = true
				}
			}
		}
	}
	var others []string
	for i := range pvs.Items {
		ref := pvs.Items[i].Spec.ClaimRef
		if ref == nil || ref.Namespace == ns || ref.Namespace == "" || !ids[storage.IdentityOf(&pvs.Items[i])] ||
			slices.Contains(others, ref.Namespace) {
			continue
		}
		others = append(others, ref.Namespace)
	}
	slices.Sort(others)
	if len(others) > maxAliasNamespaces {
		return in, fmt.Errorf("the release's storage is shared with %d other namespaces (limit %d)", len(others), maxAliasNamespaces)
	}

	pods, err := storagePods(ctx, r, ns, s)
	if err != nil {
		return in, err
	}
	in.Pods = pods
	for _, o := range others {
		var claims corev1.PersistentVolumeClaimList
		if err := r.List(ctx, &claims, client.InNamespace(o)); err != nil {
			return in, fmt.Errorf("list PersistentVolumeClaims in %s: %w", o, err)
		}
		in.Claims = append(in.Claims, claims.Items...)
		more, err := storagePods(ctx, r, o, nil)
		if err != nil {
			return in, err
		}
		in.Pods = append(in.Pods, more...)
	}
	return in, nil
}

// storagePods lists the pods of a namespace that use claims, with their owner
// for diagnostics. For the release's namespace (s set) it marks the pods of
// the new template on the target: they are the plan, not other users.
func storagePods(ctx context.Context, r client.Reader, ns string, s *Snapshot) ([]storage.Pod, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list Pods in %s: %w", ns, err)
	}
	var rss appsv1.ReplicaSetList
	if err := r.List(ctx, &rss, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list ReplicaSets in %s: %w", ns, err)
	}
	rsOwner := map[types.UID]string{}
	candidateRS := map[types.UID]bool{}
	for i := range rss.Items {
		rs := &rss.Items[i]
		rsOwner[rs.UID] = "ReplicaSet/" + rs.Name
		for _, o := range rs.OwnerReferences {
			if o.Controller != nil && *o.Controller {
				rsOwner[rs.UID] = o.Kind + "/" + o.Name
			}
		}
		if s != nil && ownedBy(rs.OwnerReferences, s.Target.UID) {
			spec := workloadSpec(s.Target)
			spec.Template = rs.Spec.Template
			candidateRS[rs.UID] = capacity.RevisionIdentity(spec) == s.Revision
		}
	}
	var out []storage.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if !storage.NeedsLookup(&p.Spec) {
			continue
		}
		sp := storage.Pod{Pod: p}
		for _, o := range p.OwnerReferences {
			if o.Controller == nil || !*o.Controller {
				continue
			}
			sp.Owner = o.Kind + "/" + o.Name
			if o.Kind == "ReplicaSet" {
				if name, ok := rsOwner[o.UID]; ok {
					sp.Owner = name
				}
				sp.Candidate = candidateRS[o.UID]
			}
		}
		out = append(out, sp)
	}
	return out, nil
}
