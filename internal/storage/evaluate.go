/*
Copyright 2026 arikle-mishmipa.
*/

package storage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
)

// noProvisioner is the provisioner of classes that only bind pre-provisioned volumes.
const noProvisioner = "kubernetes.io/no-provisioner"

const maxListedUsers = 8

// access is how one pod (template) uses one volume.
type access struct {
	mounted, writable, device, filesystem bool
}

// podAccess returns how a pod spec uses each of its volumes, over all
// containers, init containers (sidecars included) and ephemeral containers.
// A volume that no container mounts is still attached and mounted by the
// kubelet, so it counts as written unless the claim is read-only.
func podAccess(spec *corev1.PodSpec) map[string]*access {
	out := map[string]*access{}
	get := func(name string) *access {
		if out[name] == nil {
			out[name] = &access{}
		}
		return out[name]
	}
	visit := func(mounts []corev1.VolumeMount, devices []corev1.VolumeDevice) {
		for _, m := range mounts {
			a := get(m.Name)
			a.mounted, a.filesystem = true, true
			if !m.ReadOnly {
				a.writable = true
			}
		}
		for _, d := range devices {
			a := get(d.Name)
			a.mounted, a.device, a.writable = true, true, true
		}
	}
	for i := range spec.InitContainers {
		visit(spec.InitContainers[i].VolumeMounts, spec.InitContainers[i].VolumeDevices)
	}
	for i := range spec.Containers {
		visit(spec.Containers[i].VolumeMounts, spec.Containers[i].VolumeDevices)
	}
	for i := range spec.EphemeralContainers {
		visit(spec.EphemeralContainers[i].VolumeMounts, spec.EphemeralContainers[i].VolumeDevices)
	}
	for _, v := range spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		a := get(v.Name)
		if !a.mounted {
			a.writable = true
		}
		if v.PersistentVolumeClaim.ReadOnly {
			a.writable = false
		}
	}
	return out
}

// podLocal reports volume types whose data belongs to the pod alone.
func podLocal(v *corev1.Volume) bool {
	return v.EmptyDir != nil || v.ConfigMap != nil || v.Secret != nil || v.DownwardAPI != nil ||
		v.Projected != nil || v.Image != nil
}

// sourceType names a volume's source type for messages.
func sourceType(v *corev1.Volume) string {
	switch {
	case v.HostPath != nil:
		return "hostPath"
	case v.NFS != nil:
		return "nfs"
	case v.CSI != nil:
		return "inline csi"
	case v.ISCSI != nil:
		return "iscsi"
	case v.CephFS != nil:
		return "cephfs"
	case v.RBD != nil:
		return "rbd"
	case v.FC != nil:
		return "fc"
	case v.GCEPersistentDisk != nil:
		return "gcePersistentDisk"
	case v.AWSElasticBlockStore != nil:
		return "awsElasticBlockStore"
	case v.AzureDisk != nil:
		return "azureDisk"
	case v.AzureFile != nil:
		return "azureFile"
	case v.GitRepo != nil:
		return "gitRepo"
	}
	return "an unrecognised source"
}

// NeedsLookup reports whether the template uses volumes that the preflight
// must resolve with reads (claims). A template without any lets the loader
// skip all storage reads.
func NeedsLookup(spec *corev1.PodSpec) bool {
	return slices.ContainsFunc(spec.Volumes, func(v corev1.Volume) bool { return v.PersistentVolumeClaim != nil })
}

// shortHash returns the first 16 hex characters of sha256(s): a stable,
// comparable identity that does not reveal a volume handle or path.
func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// IdentityOf returns the identity of the storage behind a volume, or "" when
// its source type cannot be identified. Two volumes with the same identity
// are the same storage, whatever their names.
func IdentityOf(pv *corev1.PersistentVolume) string { return pvIdentity(pv) }

func pvIdentity(pv *corev1.PersistentVolume) string {
	s := pv.Spec.PersistentVolumeSource
	switch {
	case s.CSI != nil:
		return "csi/" + s.CSI.Driver + "/" + shortHash(s.CSI.VolumeHandle)
	case s.NFS != nil:
		return "nfs/" + shortHash(s.NFS.Server+":"+s.NFS.Path)
	case s.HostPath != nil:
		return "hostpath/" + shortHash(s.HostPath.Path)
	case s.Local != nil:
		return "local/" + shortHash(s.Local.Path)
	case s.GCEPersistentDisk != nil:
		return "gce-pd/" + shortHash(s.GCEPersistentDisk.PDName)
	case s.AWSElasticBlockStore != nil:
		return "aws-ebs/" + shortHash(s.AWSElasticBlockStore.VolumeID)
	case s.AzureDisk != nil:
		return "azure-disk/" + shortHash(s.AzureDisk.DataDiskURI)
	}
	return ""
}

// resolved is a claim resolved to its storage.
type resolved struct {
	identity   string
	pv, class  string
	modes      []corev1.PersistentVolumeAccessMode
	volumeMode corev1.PersistentVolumeMode
}

type index struct {
	claims  map[string]*corev1.PersistentVolumeClaim
	volumes map[string]*corev1.PersistentVolume
	classes map[string]*storagev1.StorageClass
}

func newIndex(in *Input) *index {
	x := &index{claims: map[string]*corev1.PersistentVolumeClaim{}, volumes: map[string]*corev1.PersistentVolume{},
		classes: map[string]*storagev1.StorageClass{}}
	for i := range in.Claims {
		c := &in.Claims[i]
		x.claims[c.Namespace+"/"+c.Name] = c
	}
	for i := range in.Volumes {
		x.volumes[in.Volumes[i].Name] = &in.Volumes[i]
	}
	for i := range in.Classes {
		x.classes[in.Classes[i].Name] = &in.Classes[i]
	}
	return x
}

// resolve maps a claim to its underlying storage, or returns the reason it
// cannot be identified. It never falls back to the claim name, except for a
// claim that dynamic provisioning will satisfy with a new volume of its own.
func (x *index) resolve(ns, name string) (resolved, Reason, string) {
	c := x.claims[ns+"/"+name]
	if c == nil {
		return resolved{}, ReasonUnknownStorageIdentity, fmt.Sprintf("claim %s/%s was not found", ns, name)
	}
	r := resolved{modes: c.Spec.AccessModes, volumeMode: corev1.PersistentVolumeFilesystem}
	if c.Spec.VolumeMode != nil {
		r.volumeMode = *c.Spec.VolumeMode
	}
	if c.Spec.StorageClassName != nil {
		r.class = *c.Spec.StorageClassName
	}
	if c.Status.Phase == corev1.ClaimBound && len(c.Status.AccessModes) > 0 {
		r.modes = c.Status.AccessModes
	}
	if c.Spec.VolumeName != "" {
		pv := x.volumes[c.Spec.VolumeName]
		if pv == nil {
			return r, ReasonUnknownStorageIdentity, fmt.Sprintf("volume %s of claim %s/%s was not found", c.Spec.VolumeName, ns, name)
		}
		if ref := pv.Spec.ClaimRef; ref != nil && (ref.Namespace != ns || ref.Name != name || (ref.UID != "" && ref.UID != c.UID)) {
			return r, ReasonUnknownStorageIdentity, fmt.Sprintf("volume %s is bound to another claim than %s/%s", pv.Name, ns, name)
		}
		r.pv = pv.Name
		if len(r.modes) == 0 {
			r.modes = pv.Spec.AccessModes
		}
		if r.identity = pvIdentity(pv); r.identity == "" {
			return r, ReasonUnknownStorageIdentity, fmt.Sprintf("volume %s has a source type whose underlying storage cannot be identified", pv.Name)
		}
		return r, "", ""
	}
	// Not bound yet.
	if r.class == "" {
		return r, ReasonUnknownStorageIdentity, fmt.Sprintf("claim %s/%s is not bound and names no storage class", ns, name)
	}
	sc := x.classes[r.class]
	switch {
	case sc == nil:
		return r, ReasonUnknownStorageIdentity, fmt.Sprintf("claim %s/%s is not bound and storage class %s was not found", ns, name, r.class)
	case sc.Provisioner == noProvisioner:
		return r, ReasonUnknownStorageIdentity, fmt.Sprintf("claim %s/%s is not bound; class %s binds a pre-provisioned volume of unknown identity", ns, name, r.class)
	}
	r.identity = "claim/" + string(c.UID)
	return r, "", ""
}

// stagePlan is the number of new-template pods at one stage.
type stagePlan struct {
	name  Stage
	pods  int64
	label string
}

// user is one existing pod using a storage identity.
type user struct {
	label    string
	writable bool
}

// classify returns the problem, if any, of total pods (writers of them
// writing) sharing storage with the given access modes.
func classify(modes []corev1.PersistentVolumeAccessMode, total, writers int64) Reason {
	if total <= 1 {
		return ""
	}
	has := func(m corev1.PersistentVolumeAccessMode) bool { return slices.Contains(modes, m) }
	switch {
	case has(corev1.ReadWriteOncePod):
		return ReasonExclusiveVolumeConflict
	case has(corev1.ReadWriteMany):
		if writers > 0 {
			return ReasonSharedWritableVolume
		}
		return ""
	case has(corev1.ReadOnlyMany):
		if writers > 0 {
			return ReasonSharedWritableVolume
		}
		return ""
	case has(corev1.ReadWriteOnce):
		if writers > 0 {
			return ReasonSharedWritableVolume
		}
		return ReasonPotentialMultiAttachConflict
	}
	return ReasonStorageCompatibilityUnknown
}

func decisionOf(r Reason) Decision {
	switch r {
	case ReasonSharedWritableVolume, ReasonExclusiveVolumeConflict, ReasonPotentialMultiAttachConflict:
		return Conflict
	case ReasonUnsupportedStorageConfiguration:
		return Unsupported
	case ReasonNoPersistentStorage:
		return NotApplicable
	case ReasonStorageCompatible:
		return Safe
	}
	return Unknown
}

// severity orders problems: conflicts first, then unsupported, then unknown.
func severity(r Reason) int {
	switch decisionOf(r) {
	case Conflict:
		return 0
	case Unsupported:
		return 1
	}
	return 2
}

// candidate is one persistent volume of the new template.
type candidate struct {
	vol      Volume
	writable bool
}

// Evaluate runs the preflight.
func Evaluate(in Input) Result {
	x := newIndex(&in)
	var res Result
	cands, problems, findings := x.candidates(&in)
	res.Findings = findings
	if len(cands) == 0 && len(problems) == 0 {
		res.Decision, res.Reason = NotApplicable, ReasonNoPersistentStorage
		res.Message = "the new template uses no persistent storage"
		res.Digest = digest(nil, nil)
		return res
	}
	users, terminating := x.users(&in)
	problems = append(problems, sharing(&in, cands, users)...)
	for _, c := range cands {
		res.Volumes = append(res.Volumes, c.vol)
	}
	slices.SortStableFunc(problems, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(severity(a.Reason), severity(b.Reason)), strings.Compare(a.Volume, b.Volume))
	})
	res.Problems = problems
	res.Digest = digest(res.Volumes, problems)
	if terminating > 0 {
		res.Findings = append(res.Findings, Finding{Kind: FindingInfo, Code: "TerminatingVolumeUser",
			Message: fmt.Sprintf("%d terminating pod(s) still use the release's storage and are counted until they are gone", terminating)})
	}
	res.Findings = append(res.Findings, Finding{Kind: FindingAssumption, Code: "StorageAPILevelOnly",
		Message: "storage is checked at the Kubernetes API level (access modes, shared volumes, read-only mounts); application data compatibility, locking and replication are not evaluated"})
	if len(problems) > 0 {
		res.Reason = problems[0].Reason
		res.Decision = decisionOf(res.Reason)
		res.Message = problems[0].Message
		if len(problems) > 1 {
			res.Message += fmt.Sprintf(" (and %d more storage problem(s))", len(problems)-1)
		}
		return res
	}
	res.Decision, res.Reason = Safe, ReasonStorageCompatible
	res.Message = fmt.Sprintf("%d persistent volume(s) checked; access is compatible", len(cands))
	return res
}

// candidates resolves the new template's volumes. Pod-local volumes are
// ignored; volume types the preflight cannot evaluate are problems.
func (x *index) candidates(in *Input) ([]candidate, []Problem, []Finding) {
	spec := &in.Template.Spec
	acc := podAccess(spec)
	cands := make([]candidate, 0, len(spec.Volumes))
	var problems []Problem
	var findings []Finding
	for i := range spec.Volumes {
		v := &spec.Volumes[i]
		switch {
		case v.PersistentVolumeClaim != nil:
		case v.Ephemeral != nil:
			findings = append(findings, Finding{Kind: FindingInfo, Code: "PerPodVolume",
				Message: fmt.Sprintf("volume %s is a generic ephemeral volume: every pod gets its own claim", v.Name)})
			continue
		case podLocal(v):
			continue
		default:
			problems = append(problems, Problem{Reason: ReasonUnsupportedStorageConfiguration, Volume: v.Name,
				Message: fmt.Sprintf("volume %s uses %s; only PersistentVolumeClaims and pod-local volumes can be checked", v.Name, sourceType(v))})
			continue
		}
		a := acc[v.Name]
		vol := Volume{Name: v.Name, Claim: v.PersistentVolumeClaim.ClaimName, ClaimNamespace: in.Namespace, ReadOnly: !a.writable}
		r, why, msg := x.resolve(in.Namespace, vol.Claim)
		vol.PV, vol.StorageClass, vol.Identity, vol.AccessModes, vol.VolumeMode = r.pv, r.class, r.identity, r.modes, r.volumeMode
		switch {
		case why != "":
			problems = append(problems, Problem{Reason: why, Volume: v.Name, Message: msg})
		case r.volumeMode == corev1.PersistentVolumeBlock && a.filesystem:
			problems = append(problems, Problem{Reason: ReasonUnsupportedStorageConfiguration, Volume: v.Name, Identity: r.identity,
				Message: fmt.Sprintf("volume %s is a raw block volume but is mounted as a filesystem", v.Name)})
		case r.volumeMode != corev1.PersistentVolumeBlock && a.device:
			problems = append(problems, Problem{Reason: ReasonUnsupportedStorageConfiguration, Volume: v.Name, Identity: r.identity,
				Message: fmt.Sprintf("volume %s is a filesystem volume but is used as a raw block device", v.Name)})
		}
		cands = append(cands, candidate{vol: vol, writable: a.writable})
	}
	return cands, problems, findings
}

// users returns the existing pods using each storage identity, other than
// the release's own pods and finished pods, and how many are terminating.
func (x *index) users(in *Input) (map[string][]user, int) {
	users := map[string][]user{}
	terminating := 0
	pods := slices.Clone(in.Pods)
	slices.SortFunc(pods, func(a, b Pod) int {
		return cmp.Or(strings.Compare(a.Pod.Namespace, b.Pod.Namespace), strings.Compare(a.Pod.Name, b.Pod.Name))
	})
	for _, p := range pods {
		if p.Candidate || p.Pod.Status.Phase == corev1.PodSucceeded || p.Pod.Status.Phase == corev1.PodFailed {
			continue
		}
		pa := podAccess(&p.Pod.Spec)
		seen := map[string]int{}
		for _, v := range p.Pod.Spec.Volumes {
			if v.PersistentVolumeClaim == nil {
				continue
			}
			r, why, _ := x.resolve(p.Pod.Namespace, v.PersistentVolumeClaim.ClaimName)
			if why != "" {
				continue
			}
			w := pa[v.Name] != nil && pa[v.Name].writable
			if i, ok := seen[r.identity]; ok {
				users[r.identity][i].writable = users[r.identity][i].writable || w
				continue
			}
			seen[r.identity] = len(users[r.identity])
			users[r.identity] = append(users[r.identity], user{label: userLabel(in.Namespace, &p), writable: w})
			if p.Pod.DeletionTimestamp != nil {
				terminating++
			}
		}
	}
	return users, terminating
}

func userLabel(ns string, p *Pod) string {
	label := "Pod/" + p.Pod.Name
	if p.Pod.Namespace != ns {
		label = "Pod/" + p.Pod.Namespace + "/" + p.Pod.Name
	}
	if p.Owner != "" {
		label += " (" + p.Owner + ")"
	}
	if p.Pod.DeletionTimestamp != nil {
		label += " terminating"
	}
	return label
}

// sharing checks, per storage identity of the new template, whether the pods
// using it at once at each stage are compatible with its access modes. It
// records the peak number of users on each candidate volume.
func sharing(in *Input, cands []candidate, users map[string][]user) []Problem {
	byID := map[string][]int{}
	var ids []string
	for i, c := range cands {
		if c.vol.Identity == "" {
			continue
		}
		if _, ok := byID[c.vol.Identity]; !ok {
			ids = append(ids, c.vol.Identity)
		}
		byID[c.vol.Identity] = append(byID[c.vol.Identity], i)
	}
	stages := []stagePlan{{StageCandidate, int64(in.CandidateReplicas),
		fmt.Sprintf("%d planned pod(s) of the new template", in.CandidateReplicas)}}
	if in.PromotionReplicas > 0 {
		stages = append(stages, stagePlan{StagePromotion, int64(in.CandidateReplicas) + int64(in.PromotionReplicas),
			fmt.Sprintf("%d planned pod(s) of the new template (%d first-stage + %d promoted)",
				in.CandidateReplicas+in.PromotionReplicas, in.CandidateReplicas, in.PromotionReplicas)})
	}
	var problems []Problem
	for _, id := range ids {
		idx := byID[id]
		writable := false
		for _, i := range idx {
			writable = writable || cands[i].writable
		}
		first := &cands[idx[0]].vol
		peak, p := checkStages(stages, first, users[id], writable)
		if p != nil {
			p.Identity = id
			problems = append(problems, *p)
		}
		for _, i := range idx {
			cands[i].vol.Users = int32(min(peak, 1<<30))
		}
	}
	return problems
}

// checkStages returns the peak number of users and the first problem.
func checkStages(stages []stagePlan, v *Volume, others []user, writable bool) (int64, *Problem) {
	var otherWriters int64
	for _, u := range others {
		if u.writable {
			otherWriters++
		}
	}
	var peak int64
	for _, st := range stages {
		total := int64(len(others)) + st.pods
		writers := otherWriters
		if writable {
			writers += st.pods
		}
		peak = max(peak, total)
		why := classify(v.AccessModes, total, writers)
		if why == "" {
			continue
		}
		listed := make([]string, 0, min(len(others), maxListedUsers-1)+1)
		listed = append(listed, st.label)
		for _, u := range others {
			if len(listed) == maxListedUsers {
				break
			}
			listed = append(listed, u.label)
		}
		return peak, &Problem{Reason: why, Volume: v.Name, Stage: st.name, Users: listed,
			Message: conflictMessage(why, v, total, writers, st.name)}
	}
	return peak, nil
}

func conflictMessage(why Reason, v *Volume, total, writers int64, st Stage) string {
	modes := make([]string, 0, len(v.AccessModes))
	for _, m := range v.AccessModes {
		modes = append(modes, string(m))
	}
	at := fmt.Sprintf("volume %s (claim %s, %s) would be used by %d pods at once during %s", v.Name, v.Claim,
		strings.Join(modes, ","), total, strings.ToLower(string(st)))
	switch why {
	case ReasonExclusiveVolumeConflict:
		return at + "; ReadWriteOncePod allows one pod, even read-only"
	case ReasonSharedWritableVolume:
		return fmt.Sprintf("%s and %d of them write; shared writable storage is blocked", at, writers)
	case ReasonPotentialMultiAttachConflict:
		return at + "; ReadWriteOnce attaches to one node, so pods on other nodes cannot mount it even read-only"
	}
	return at + "; its access modes are unknown"
}

// digest hashes the storage facts of the template (not the pods using them).
func digest(vols []Volume, problems []Problem) string {
	type fact struct {
		Name, Claim, PV, Class, Identity string
		Modes                            []corev1.PersistentVolumeAccessMode
		Mode                             corev1.PersistentVolumeMode
		ReadOnly                         bool
	}
	facts := make([]fact, 0, len(vols)+len(problems))
	for _, v := range vols {
		facts = append(facts, fact{v.Name, v.ClaimNamespace + "/" + v.Claim, v.PV, v.StorageClass, v.Identity,
			v.AccessModes, v.VolumeMode, v.ReadOnly})
	}
	for _, p := range problems {
		if p.Reason == ReasonUnsupportedStorageConfiguration || p.Reason == ReasonUnknownStorageIdentity {
			facts = append(facts, fact{Name: p.Volume, Identity: string(p.Reason) + ":" + p.Message})
		}
	}
	slices.SortStableFunc(facts, func(a, b fact) int { return strings.Compare(a.Name, b.Name) })
	b, _ := json.Marshal(facts)
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}
