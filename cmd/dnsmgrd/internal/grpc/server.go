package grpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

const shutdownTimeout = 10 * time.Second

type Server struct {
	log       *slog.Logger
	srv       *grpc.Server
	health    *health.Health // nil on the cluster listener
	listeners []net.Listener
}

// New serves the client API on the unix socket and the optional TCP address.
func New(
	ctx context.Context,
	cfg *configv1.Listen,
	h Handlers,
	hs *health.Health,
	now func() time.Time,
	log *slog.Logger,
) (*Server, error) {
	srv, err := newGRPCServer(cfg.GetReflection(), clientServices(h, hs), now, log)
	if err != nil {
		return nil, err
	}

	listeners, err := listen(ctx, cfg, log)
	if err != nil {
		return nil, err
	}

	return &Server{log: log, srv: srv, health: hs, listeners: listeners}, nil
}

// NewCluster serves ClusterService and forwarded writes on cluster.listen.
func NewCluster(
	ctx context.Context,
	addr string,
	c dnsmgrv1.ClusterServiceServer,
	write dnsmgrv1.DnsWriteServiceServer,
	now func() time.Time,
	log *slog.Logger,
) (*Server, error) {
	srv, err := newGRPCServer(false, clusterServices(c, write), now, log)
	if err != nil {
		return nil, err
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen cluster %s: %w", addr, err)
	}

	log.Warn("cluster listener without tls or authentication", "addr", l.Addr())

	return &Server{log: log, srv: srv, listeners: []net.Listener{l}}, nil
}

// Addr is the first listener's address; with port 0 in the config it is the
// port the kernel chose.
func (s *Server) Addr() net.Addr { return s.listeners[0].Addr() }

func (s *Server) Run(ctx context.Context, eg *errgroup.Group) {
	for _, l := range s.listeners {
		eg.Go(func() error {
			s.log.Info("serving grpc", "addr", l.Addr().String())

			if err := s.srv.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				return fmt.Errorf("serve %s: %w", l.Addr(), err)
			}

			return nil
		})
	}

	eg.Go(func() error {
		<-ctx.Done()

		s.stop()

		return nil
	})
}

// Close releases the listeners of a server that never ran.
func (s *Server) Close() {
	for _, l := range s.listeners {
		_ = l.Close()
	}
}

func (s *Server) stop() {
	if s.health != nil {
		s.health.Shutdown()
	}

	done := make(chan struct{})

	go func() {
		s.srv.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(shutdownTimeout):
		s.log.Warn("graceful stop timed out, closing connections", "timeout", shutdownTimeout)
		s.srv.Stop()
		<-done
	}
}
