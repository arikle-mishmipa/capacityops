package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
	"github.com/arikle-mishmipa/capacityops/internal/reservation"
)

// Ledger benchmark (Phase D closure). It runs only with CAPACITYOPS_BENCH=1
// and measures, against envtest's real kube-apiserver and etcd, what one
// ledger of 1, 10, 50, 100 and 256 reservations costs. Timings depend on the
// machine and on envtest; they are indicative, not a capacity guarantee.

// apiCounts counts API calls made through a countingClient.
type apiCounts struct {
	mu        sync.Mutex
	calls     int
	writes    int
	conflicts int
}

func (a *apiCounts) add(write bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if write {
		a.writes++
	}
	if apierrors.IsConflict(err) {
		a.conflicts++
	}
}

func (a *apiCounts) snapshot() apiCounts {
	a.mu.Lock()
	defer a.mu.Unlock()
	return apiCounts{calls: a.calls, writes: a.writes, conflicts: a.conflicts}
}

type countingClient struct {
	client.Client
	n *apiCounts
}

func (c countingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	err := c.Client.Get(ctx, key, obj, opts...)
	c.n.add(false, err)
	return err
}

func (c countingClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	err := c.Client.List(ctx, list, opts...)
	c.n.add(false, err)
	return err
}

func (c countingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	err := c.Client.Create(ctx, obj, opts...)
	c.n.add(true, err)
	return err
}

func (c countingClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	err := c.Client.Update(ctx, obj, opts...)
	c.n.add(true, err)
	return err
}

func (c countingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	err := c.Client.Patch(ctx, obj, patch, opts...)
	c.n.add(true, err)
	return err
}

func (c countingClient) Status() client.SubResourceWriter {
	return countingStatus{SubResourceWriter: c.Client.Status(), n: c.n}
}

type countingStatus struct {
	client.SubResourceWriter
	n *apiCounts
}

func (s countingStatus) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	err := s.SubResourceWriter.Update(ctx, obj, opts...)
	s.n.add(true, err)
	return err
}

func (s countingStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	err := s.SubResourceWriter.Patch(ctx, obj, patch, opts...)
	s.n.add(true, err)
	return err
}

// benchOp is one measured operation.
type benchOp struct {
	took      time.Duration
	calls     int
	writes    int
	conflicts int
	allocated uint64
}

func measure(n *apiCounts, fn func()) benchOp {
	var before, after runtime.MemStats
	start := n.snapshot()
	runtime.GC()
	runtime.ReadMemStats(&before)
	t0 := time.Now()
	fn()
	took := time.Since(t0)
	runtime.ReadMemStats(&after)
	end := n.snapshot()
	return benchOp{took: took, calls: end.calls - start.calls, writes: end.writes - start.writes,
		conflicts: end.conflicts - start.conflicts, allocated: after.TotalAlloc - before.TotalAlloc}
}

type benchRow struct {
	entries    int
	bytes      int
	approve    benchOp
	noop       benchOp
	concurrent int
	contended  benchOp
	sweep      benchOp
	heapInuse  uint64
}

// ghostEntries returns n copies of template that belong to requests which do
// not exist, in another namespace, so they occupy ledger slots without
// charging the fixture namespace's quota.
func ghostEntries(f *fixture, template capacityv1alpha1.LedgerReservation, n int, state capacityv1alpha1.ReservationState) []capacityv1alpha1.LedgerReservation {
	out := make([]capacityv1alpha1.LedgerReservation, 0, n)
	for i := range n {
		e := *template.DeepCopy()
		uid := types.UID(fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1))
		e.ID = reservation.EntryID(uid)
		e.Request = capacityv1alpha1.ReservationOwner{Namespace: f.ns + "-gone", Name: fmt.Sprintf("ghost-%d", i), UID: uid}
		e.State = state
		out = append(out, e)
	}
	return out
}

func setLedger(f *fixture, entries []capacityv1alpha1.LedgerReservation) {
	Eventually(func() error {
		p := f.getPolicy()
		p.Status.Reservations = entries
		return k8sClient.Status().Update(ctx, p)
	}).Should(Succeed())
}

func reconcileOnce(r *ReleaseRequestReconciler, rr *capacityv1alpha1.ReleaseRequest) {
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rr)})
	Expect(err).NotTo(HaveOccurred())
}

func benchLedger(n int) benchRow {
	f := newFixture(func(s *capacityv1alpha1.CapacityPolicySpec) { s.MaxConcurrentRollouts = 16 })
	f.quota("compute", rlist("requests.cpu", "1000", "pods", "5000"), rlist("requests.cpu", "0", "pods", "0"))
	counts := &apiCounts{}
	cc := countingClient{Client: k8sClient, n: counts}
	r := f.reconciler(cc)

	By(fmt.Sprintf("%d entries: a template entry from one real approval", n))
	f.blueGreen("seed", "10m")
	seed := f.settle(f.release("seed-1", "seed", nil))
	template := *entryOf(seed)
	template.State = capacityv1alpha1.ReservationActive
	Expect(k8sClient.Delete(ctx, seed)).To(Succeed())

	row := benchRow{entries: n}
	By("approval latency: one new request with n-1 entries already in the ledger")
	setLedger(f, ghostEntries(f, template, n-1, capacityv1alpha1.ReservationActive))
	f.blueGreen("app", "10m")
	rr := f.release("app-1", "app", nil)
	row.approve = measure(counts, func() { reconcileOnce(r, rr) })
	Expect(f.get(rr).Status.Phase).To(Equal(capacityv1alpha1.PhaseApproved))
	raw, err := json.Marshal(f.getPolicy())
	Expect(err).NotTo(HaveOccurred())
	row.bytes = len(raw)
	Expect(f.ledger()).To(HaveLen(n))

	By("reconciliation latency: the same request again (no change)")
	row.noop = measure(counts, func() { reconcileOnce(r, rr) })

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	row.heapInuse = ms.HeapInuse

	By("contention: k new requests decided at once by two operator instances")
	Expect(k8sClient.Delete(ctx, rr)).To(Succeed())
	row.concurrent = min(8, n)
	setLedger(f, ghostEntries(f, template, n-row.concurrent, capacityv1alpha1.ReservationActive))
	// One namespace per request (same policy, same ledger): within a namespace
	// the queue is strict FIFO (D24), so only cross-namespace requests contend
	// for the ledger at the same moment.
	rrs := make([]*capacityv1alpha1.ReleaseRequest, 0, row.concurrent)
	for i := range row.concurrent {
		g := *f
		g.ns = fmt.Sprintf("%s-c%d", f.ns, i)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: g.ns,
			Labels: map[string]string{nsLabel: f.ns}}})).To(Succeed())
		g.blueGreen("app", "10m")
		rrs = append(rrs, g.release("app-1", "app", nil))
	}
	r2 := f.reconciler(cc)
	row.contended = measure(counts, func() {
		var wg sync.WaitGroup
		for i, x := range rrs {
			rec := r
			if i%2 == 1 {
				rec = r2
			}
			wg.Go(func() {
				defer GinkgoRecover()
				reconcileOnce(rec, x)
			})
		}
		wg.Wait()
	})
	Expect(f.ledger()).To(HaveLen(n), "every contended request got exactly one entry")

	By("sweeper: n orphaned, unclaimed entries")
	for _, x := range rrs {
		Expect(k8sClient.Delete(ctx, x)).To(Succeed())
	}
	setLedger(f, ghostEntries(f, template, n, capacityv1alpha1.ReservationReserved))
	f.sweep.Client, f.sweep.APIReader = cc, cc
	f.sweep.Store = &reservation.Store{Reader: cc, Writer: cc}
	row.sweep = measure(counts, func() { sweepPolicy(f) })
	Expect(f.ledger()).To(BeEmpty())
	return row
}

var _ = Describe("Ledger benchmark (Phase D closure)", Label("bench"), func() {
	It("measures ledger cost at 1, 10, 50, 100 and 256 reservations", func() {
		if os.Getenv("CAPACITYOPS_BENCH") != "1" {
			Skip("set CAPACITYOPS_BENCH=1 to run the ledger benchmark")
		}
		var b strings.Builder
		b.WriteString("| Entries | Policy JSON bytes | Approval | Approval API calls (writes) | No-op reconcile | No-op API calls (writes) | Concurrent requests | Contended wall time | Contended API calls (writes) | 409 conflicts | Sweep | Sweep API calls (writes) | Alloc per approval | Alloc per sweep | Heap in use |\n")
		b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		for _, n := range []int{1, 10, 50, 100, capacityv1alpha1.MaxLedgerEntries} {
			x := benchLedger(n)
			fmt.Fprintf(&b, "| %d | %d | %s | %d (%d) | %s | %d (%d) | %d | %s | %d (%d) | %d | %s | %d (%d) | %.1f MiB | %.1f MiB | %.1f MiB |\n",
				x.entries, x.bytes, x.approve.took.Round(time.Millisecond), x.approve.calls, x.approve.writes,
				x.noop.took.Round(time.Millisecond), x.noop.calls, x.noop.writes,
				x.concurrent, x.contended.took.Round(time.Millisecond), x.contended.calls, x.contended.writes, x.contended.conflicts,
				x.sweep.took.Round(time.Millisecond), x.sweep.calls, x.sweep.writes,
				float64(x.approve.allocated)/(1<<20), float64(x.sweep.allocated)/(1<<20), float64(x.heapInuse)/(1<<20))
		}
		AddReportEntry("ledger benchmark", b.String())
		if out := os.Getenv("CAPACITYOPS_BENCH_OUT"); out != "" {
			Expect(os.WriteFile(out, []byte(b.String()), 0o600)).To(Succeed())
		}
	})
})
