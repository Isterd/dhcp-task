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
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

const shutdownTimeout = 10 * time.Second

type Server struct {
	log       *slog.Logger
	srv       *grpc.Server
	health    *health.Health
	listeners []net.Listener
}

func New(
	ctx context.Context,
	cfg *configv1.Listen,
	svc Service,
	now func() time.Time,
	log *slog.Logger,
) (*Server, error) {
	h := health.New()

	srv, err := newGRPCServer(cfg.GetReflection(), svc, h, now, log)
	if err != nil {
		return nil, err
	}

	listeners, err := listen(ctx, cfg, log)
	if err != nil {
		return nil, err
	}

	return &Server{
		log:       log,
		srv:       srv,
		health:    h,
		listeners: listeners,
	}, nil
}

func (s *Server) Health() *health.Health { return s.health }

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
	s.health.Shutdown()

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
