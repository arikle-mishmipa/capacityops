/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Stage names the Flagger hook being answered.
type Stage string

// Hooks served.
const (
	StageRollout   Stage = "confirm-rollout"
	StagePromotion Stage = "confirm-promotion"
	StageRollback  Stage = "rollback"
)

// Verdict is the release controller's answer to one gate call.
type Verdict struct {
	// Allowed means the ledger authorizes the release now (and, at
	// confirm-promotion, the promotion still passes its checks). In audit
	// mode it is always true.
	Allowed bool
	// Mode is the governing policy's mode, or "" when no single policy governs.
	Mode string
	// Definite means the request is open and bound to the live revision, so a
	// refusal is a decision about that revision, not a transient state.
	Definite bool
	Code     string
	Message  string
}

// Decider runs one release decision and answers from the ledger. The
// ReleaseRequest controller implements it.
type Decider interface {
	Gate(ctx context.Context, key types.NamespacedName, stage Stage) (Verdict, error)
	NamespaceMode(ctx context.Context, ns string) (string, error)
}

// Payload is Flagger's webhook body (v1.45.0). Checksum is informational: it
// usually names the previous revision (Phase 1, E1) and is never the identity.
type Payload struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Phase     string            `json:"phase"`
	Checksum  string            `json:"checksum"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

const (
	maxBody        = 64 << 10
	requestTimeout = 8 * time.Second
	maxAttempts    = 10
	managedByLabel = "app.kubernetes.io/managed-by"
	sourceLabel    = "capacityops.io/source"
	// CreatedByAnnotation names the gate hook whose call created a request.
	// Only CapacityOps creates Flagger requests (status-integrity policy).
	CreatedByAnnotation = "capacityops.io/created-by-hook"
	maxChecksumSize     = 128
	kindDeployment      = "Deployment"
)

// ErrNameTaken means a ReleaseRequest with the gate's deterministic name
// exists but does not describe this canary's live revision.
var ErrNameTaken = errors.New("ReleaseRequest name is taken by a request that does not match the canary")

// ErrAlreadyPromoted means the call asks to roll out the revision Flagger
// promoted last, with nothing started since: a replayed or stale call. No new
// request or reservation is created for it.
var ErrAlreadyPromoted = errors.New("this revision is already promoted and Flagger has started nothing since; nothing to roll out")

// Handler serves the gate endpoints. Every answer is computed from fresh
// reads; nothing is held open while waiting for capacity (the caller retries).
type Handler struct {
	// Reader must be uncached (the manager's API reader).
	Reader client.Reader
	// Writer creates ReleaseRequests.
	Writer  client.Writer
	Decider Decider
	Log     logr.Logger
	// Callers, when set, admits only calls from verified Flagger pods (D39).
	Callers *CallerVerifier
	// Lock, when set, confirms the revision lock before an enforce-mode
	// confirm-rollout answers 200 (D37).
	Lock  *LockProber
	slots chan struct{}
}

// NewHandler returns a handler that serves at most maxInFlight calls at once;
// further calls are refused with 503 (Flagger retries on its next interval).
func NewHandler(r client.Reader, w client.Writer, d Decider, log logr.Logger, maxInFlight int) *Handler {
	return &Handler{Reader: r, Writer: w, Decider: d, Log: log, slots: make(chan struct{}, max(maxInFlight, 1))}
}

// Routes returns the gate's HTTP routes.
func (h *Handler) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/gate/"+string(StageRollout), h.endpoint(StageRollout))
	mux.Handle("/gate/"+string(StagePromotion), h.endpoint(StagePromotion))
	mux.Handle("/gate/"+string(StageRollback), h.endpoint(StageRollback))
	return mux
}

// Response is a gate answer. For confirm hooks 200 lets Flagger proceed and
// anything else holds it. For the rollback hook 200 aborts the rollout and
// anything else does not.
type Response struct {
	Status int
	Text   string
}

func (h *Handler) endpoint(stage Stage) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		select {
		case h.slots <- struct{}{}:
			defer func() { <-h.slots }()
		default:
			http.Error(w, "busy; retry on the next interval", http.StatusServiceUnavailable)
			return
		}
		if h.Callers != nil {
			vctx, vcancel := context.WithTimeout(req.Context(), requestTimeout)
			pod, err := h.Callers.Verify(vctx, req.RemoteAddr)
			vcancel()
			if err != nil {
				h.Log.Info("Gate call refused: caller not verified", "hook", string(stage), "remote", req.RemoteAddr,
					"reason", err.Error())
				http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
				return
			}
			h.Log.V(1).Info("Gate caller verified", "pod", pod)
		}
		var pl Payload
		dec := json.NewDecoder(io.LimitReader(req.Body, maxBody))
		if err := dec.Decode(&pl); err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		if len(validation.IsDNS1123Subdomain(pl.Name)) > 0 || len(validation.IsDNS1123Label(pl.Namespace)) > 0 {
			http.Error(w, "invalid canary name or namespace", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), requestTimeout)
		defer cancel()
		a := h.Answer(ctx, stage, pl)
		h.Log.Info("Gate answered", "hook", string(stage), "namespace", pl.Namespace, "canary", pl.Name,
			"canaryPhase", pl.Phase, "status", a.Status, "answer", a.Text)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(a.Status)
		_, _ = io.WriteString(w, a.Text+"\n")
	})
}

// Answer computes the gate's answer for one call.
func (h *Handler) Answer(ctx context.Context, stage Stage, pl Payload) Response {
	noAbort := func(status int, text string) Response {
		if stage == StageRollback {
			return Response{http.StatusConflict, "no rollback: " + text}
		}
		return Response{status, text}
	}
	canary, err := GetCanary(ctx, h.Reader, pl.Namespace, pl.Name)
	switch {
	case errors.Is(err, ErrNotInstalled):
		return noAbort(http.StatusServiceUnavailable, "the Flagger Canary API is not installed")
	case apierrors.IsNotFound(err):
		return noAbort(http.StatusNotFound, "canary not found")
	case err != nil:
		return noAbort(http.StatusServiceUnavailable, "cannot read the canary: "+err.Error())
	}
	if stage == StageRollback && !canary.Analysing() {
		return noAbort(0, "the canary is "+canary.Phase+", not analysing")
	}
	if canary.TargetKind != kindDeployment {
		mode, err := h.Decider.NamespaceMode(ctx, pl.Namespace)
		if err == nil && mode == string(capacityv1alpha1.ModeAudit) && stage != StageRollback {
			return Response{http.StatusOK, "audit mode: target kind " + canary.TargetKind + " is not evaluated"}
		}
		return noAbort(http.StatusForbidden, "Unsupported: CapacityOps gates Deployment targets only, not "+canary.TargetKind)
	}
	rr, err := h.EnsureRelease(ctx, canary, pl.Checksum, stage)
	if err != nil {
		status := http.StatusServiceUnavailable
		switch {
		case errors.Is(err, ErrNameTaken) || apierrors.IsNotFound(err):
			status = http.StatusForbidden
		case errors.Is(err, ErrAlreadyPromoted):
			status = http.StatusConflict
		}
		return noAbort(status, err.Error())
	}
	key := types.NamespacedName{Namespace: rr.Namespace, Name: rr.Name}
	v, err := h.Decider.Gate(ctx, key, stage)
	if err != nil {
		return noAbort(http.StatusServiceUnavailable, "cannot evaluate "+rr.Name+": "+err.Error())
	}
	text := fmt.Sprintf("%s [%s]: %s", rr.Name, v.Code, v.Message)
	if stage == StageRollback {
		if !v.Allowed && v.Definite && v.Mode == string(capacityv1alpha1.ModeEnforce) {
			return Response{http.StatusOK, "rollback: the running revision is not authorized: " + text}
		}
		return noAbort(0, text)
	}
	if v.Allowed {
		if h.Lock != nil && stage == StageRollout && v.Mode == string(capacityv1alpha1.ModeEnforce) {
			if err := h.Lock.Confirm(ctx, rr.Namespace, rr.Spec.Target.Name); err != nil {
				return Response{http.StatusServiceUnavailable, "held: approved, but " + err.Error() + "; retry on the next interval"}
			}
			// The lock now refuses template changes. One may have landed
			// between the ledger write and the lock taking effect: re-read
			// the target, so 200 is only ever given for the revision that is
			// locked in place.
			var target appsv1.Deployment
			if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: rr.Namespace, Name: rr.Spec.Target.Name}, &target); err != nil {
				return Response{http.StatusServiceUnavailable, "held: cannot re-read the target: " + err.Error()}
			}
			if live := reservation.RevisionOf(&target); live != rr.Spec.ExpectedIdentity {
				return Response{http.StatusConflict, fmt.Sprintf("held: the target changed to revision %s while the lock "+
					"was being established; %s will be superseded", live, rr.Name)}
			}
		}
		return Response{http.StatusOK, "approved: " + text}
	}
	return Response{http.StatusForbidden, "held: " + text}
}

// EnsureRelease creates or gets the ReleaseRequest for the canary's live
// revision. Its name is derived from the canary, the live revision and the
// target and primary UIDs, so duplicate and concurrent calls (from Flagger
// retries or from several CapacityOps replicas) converge on one request: a
// concurrent create fails with AlreadyExists and the existing request is used.
//
// A request that ended without deploying this revision for good (Completed
// by a later revert, Superseded, Expired, or Failed by a Flagger rollback) is
// followed by a new one with an attempt suffix. A request cancelled by a user
// or failed by CapacityOps (queue timeout) is kept, and the gate keeps holding.
func (h *Handler) EnsureRelease(ctx context.Context, canary *Canary, checksum string, stage Stage) (*capacityv1alpha1.ReleaseRequest, error) {
	ns := canary.Namespace
	var target, primary appsv1.Deployment
	if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: canary.TargetName}, &target); err != nil {
		return nil, fmt.Errorf("target Deployment %s: %w", canary.TargetName, err)
	}
	if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: canary.PrimaryName()}, &primary); err != nil {
		return nil, fmt.Errorf("primary Deployment %s (not initialized by Flagger?): %w", canary.PrimaryName(), err)
	}
	revision := reservation.RevisionOf(&target)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		name := releaseName(canary.Name, revision, target.UID, primary.UID, attempt)
		var rr capacityv1alpha1.ReleaseRequest
		err := h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &rr)
		if apierrors.IsNotFound(err) {
			rr = *newRelease(name, canary, &target, &primary, revision, checksum)
			if stage != "" {
				rr.Annotations = map[string]string{CreatedByAnnotation: string(stage)}
			}
			err = h.Writer.Create(ctx, &rr)
			if err == nil {
				h.Log.Info("ReleaseRequest created for canary", "namespace", ns, "canary", canary.Name, "releaseRequest", name,
					"revision", revision)
				return &rr, nil
			}
			if !apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("create ReleaseRequest %s: %w", name, err)
			}
			// A concurrent call created it: use that one.
			err = h.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &rr)
		}
		if err != nil {
			return nil, fmt.Errorf("read ReleaseRequest %s: %w", name, err)
		}
		if !matches(&rr, canary, &target, &primary, revision) {
			return nil, fmt.Errorf("%s: %w", name, ErrNameTaken)
		}
		if !retryable(&rr) {
			return &rr, nil
		}
		promoted, err := h.latestPromotion(ctx, canary, &rr)
		if err != nil {
			return nil, err
		}
		if promoted {
			return nil, fmt.Errorf("%s: %w", rr.Name, ErrAlreadyPromoted)
		}
	}
	return nil, fmt.Errorf("revision %s of canary %s ended %d times; delete old ReleaseRequests to retry",
		revision, canary.Name, maxAttempts)
}

// latestPromotion reports whether rr (Completed: promoted) is the canary's
// most recent promotion and Flagger has started nothing since. Flagger calls
// confirm-rollout only for a target that differs from its last applied spec,
// so such a call is a replay: re-attempting would reserve capacity and lock
// the target for a rollout that will never start. A revert to an earlier
// revision (another promotion since) and a revert after a failed rollout
// (Flagger applied something else since) still get a new attempt.
func (h *Handler) latestPromotion(ctx context.Context, canary *Canary, rr *capacityv1alpha1.ReleaseRequest) (bool, error) {
	if rr.Status.Phase != capacityv1alpha1.PhaseCompleted || rr.Status.ReasonCode != capacityv1alpha1.ReasonCanarySucceeded ||
		canary.LastAppliedSpec == "" || canary.LastAppliedSpec != canary.LastPromotedSpec {
		return false, nil
	}
	var list capacityv1alpha1.ReleaseRequestList
	if err := h.Reader.List(ctx, &list, client.InNamespace(canary.Namespace),
		client.MatchingLabels{sourceLabel: "flagger"}); err != nil {
		return false, fmt.Errorf("list ReleaseRequests: %w", err)
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.UID == rr.UID || o.Spec.Flagger == nil || o.Spec.Flagger.CanaryName != canary.Name ||
			o.Status.Phase != capacityv1alpha1.PhaseCompleted || o.Status.ReasonCode != capacityv1alpha1.ReasonCanarySucceeded {
			continue
		}
		if later(o, rr) {
			return false, nil
		}
	}
	return true, nil
}

// later orders requests by creation, then by name (attempt suffixes sort after).
func later(a, b *capacityv1alpha1.ReleaseRequest) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return b.CreationTimestamp.Before(&a.CreationTimestamp)
	}
	return a.Name > b.Name
}

// retryable reports a request that ended without leaving this revision deployed.
func retryable(rr *capacityv1alpha1.ReleaseRequest) bool {
	switch rr.Status.Phase {
	case capacityv1alpha1.PhaseCompleted, capacityv1alpha1.PhaseSuperseded, capacityv1alpha1.PhaseExpired:
		return true
	case capacityv1alpha1.PhaseFailed:
		return rr.Status.ReasonCode == capacityv1alpha1.ReasonCanaryFailed
	}
	return false
}

func matches(rr *capacityv1alpha1.ReleaseRequest, canary *Canary, target, primary *appsv1.Deployment, revision string) bool {
	s := rr.Spec
	return s.Source == capacityv1alpha1.SourceFlagger && s.Flagger != nil && s.Flagger.CanaryName == canary.Name &&
		s.Target.Name == target.Name && s.Target.UID == target.UID &&
		s.Baseline != nil && s.Baseline.Name == primary.Name && s.Baseline.UID == primary.UID &&
		s.ExpectedIdentity == revision && s.Replicas == nil && s.Strategy == capacityv1alpha1.StrategyBlueGreen
}

// releaseName is <canary>-<10 hex of hash(revision, target UID, primary UID)>,
// with "-r<n>" for attempts after the first.
func releaseName(canary, revision string, target, primary types.UID, attempt int) string {
	sum := sha256.Sum256([]byte(revision + "/" + string(target) + "/" + string(primary)))
	base := canary
	if len(base) > 230 {
		base = strings.TrimRight(base[:230], "-.")
	}
	name := base + "-" + hex.EncodeToString(sum[:5])
	if attempt > 1 {
		name += fmt.Sprintf("-r%d", attempt)
	}
	return name
}

func newRelease(name string, canary *Canary, target, primary *appsv1.Deployment, revision, checksum string) *capacityv1alpha1.ReleaseRequest {
	if len(checksum) > maxChecksumSize {
		checksum = checksum[:maxChecksumSize]
	}
	label := ""
	if cs := target.Spec.Template.Spec.Containers; len(cs) > 0 {
		label = cs[0].Image
		if len(label) > 253 {
			label = label[:253]
		}
	}
	return &capacityv1alpha1.ReleaseRequest{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: canary.Namespace,
			Labels: map[string]string{managedByLabel: "capacityops", sourceLabel: "flagger"},
			// The Canary owns its requests: deleting it deletes them, and the
			// ledger sweeper then releases their reservations once safe.
			OwnerReferences: []metav1.OwnerReference{{APIVersion: CanaryGVK.GroupVersion().String(), Kind: CanaryGVK.Kind,
				Name: canary.Name, UID: canary.UID}}},
		Spec: capacityv1alpha1.ReleaseRequestSpec{
			Target:           capacityv1alpha1.WorkloadReference{APIVersion: "apps/v1", Kind: kindDeployment, Name: target.Name, UID: target.UID},
			Baseline:         &capacityv1alpha1.WorkloadReference{APIVersion: "apps/v1", Kind: kindDeployment, Name: primary.Name, UID: primary.UID},
			Revision:         label,
			ExpectedIdentity: revision,
			Strategy:         capacityv1alpha1.StrategyBlueGreen,
			Source:           capacityv1alpha1.SourceFlagger,
			Flagger:          &capacityv1alpha1.FlaggerReference{CanaryName: canary.Name, Checksum: checksum},
		},
	}
}
