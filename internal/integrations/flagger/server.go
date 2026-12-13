/*
Copyright 2026 arikle-mishmipa.
*/

package flagger

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/go-logr/logr"
)

// Server serves the gate on its own port, separate from metrics and probes.
// It runs on every replica (no leader election): every decision is protected
// by the ledger's compare-and-swap, not by leadership (D12). The Service in
// front of it is ClusterIP only; the gate must never be exposed outside the
// cluster.
type Server struct {
	Addr    string
	Handler http.Handler
	Log     logr.Logger
	// ready is closed once the listener is bound.
	ready chan struct{}
}

// NewServer returns a gate server for addr.
func NewServer(addr string, h http.Handler, log logr.Logger) *Server {
	return &Server{Addr: addr, Handler: h, Log: log, ready: make(chan struct{})}
}

// NeedLeaderElection is false: every replica answers.
func (s *Server) NeedLeaderElection() bool { return false }

// Ready reports whether the listener is bound (a readiness check).
func (s *Server) Ready(_ *http.Request) error {
	select {
	case <-s.ready:
		return nil
	default:
		return errors.New("gate server not listening yet")
	}
}

// Start serves until ctx is done.
func (s *Server) Start(ctx context.Context) error {
	srv := &http.Server{Handler: s.Handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.Addr)
	if err != nil {
		return err
	}
	close(s.ready)
	s.Log.Info("Flagger gate listening", "address", ln.Addr().String())
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err = srv.Serve(ln)
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
