package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/xmahdi1/netstate/internal/app"
)

const defaultListen = "127.0.0.1:8080"

var ErrInvalidServerConfig = errors.New("invalid API server configuration")

// ServerConfig comes from the operator. Listen uses a literal IP and port.
type ServerConfig struct {
	Listen          string
	CertificateFile string
	PrivateKeyFile  string
	Logger          *slog.Logger
}

// Server routes through the API authorizer and request limits.
type Server struct {
	http       *http.Server
	mux        *http.ServeMux
	authorizer *Authorizer
	limits     *requestLimits
	readRoutes *readRoutes
	jobRoutes  *jobRoutes
}

func NewServer(config ServerConfig, authorizer *Authorizer) (*Server, error) {
	if authorizer == nil || len(authorizer.credentials) == 0 {
		return nil, ErrInvalidServerConfig
	}
	if config.Listen == "" {
		config.Listen = defaultListen
	}
	address, err := netip.ParseAddrPort(config.Listen)
	if err != nil || address.Addr().Zone() != "" {
		return nil, ErrInvalidServerConfig
	}
	tlsConfig, err := listenerTLS(config, address.Addr().Unmap().IsLoopback())
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	server := &http.Server{
		Addr:              address.String(),
		Handler:           mux,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	if config.Logger != nil {
		server.ErrorLog = log.New(serverErrorLog{config.Logger}, "", 0)
	}
	auth := *authorizer
	auth.logger = config.Logger
	return &Server{http: server, mux: mux, authorizer: &auth, limits: newRequestLimits()}, nil
}

// serverErrorLog keeps net/http details such as panic text and peer addresses
// out of operator logs. Route denials are logged with their own correlation ID.
type serverErrorLog struct{ logger *slog.Logger }

func (l serverErrorLog) Write(message []byte) (int, error) {
	stage := "request"
	if bytes.HasPrefix(message, []byte("http: TLS handshake error")) {
		stage = "tls_handshake"
	}
	l.logger.Warn("HTTP server error", "stage", stage)
	return len(message), nil
}

func listenerTLS(config ServerConfig, loopback bool) (*tls.Config, error) {
	if loopback && config.CertificateFile == "" && config.PrivateKeyFile == "" {
		return nil, nil
	}
	if config.CertificateFile == "" || config.PrivateKeyFile == "" {
		return nil, ErrInvalidServerConfig
	}
	certificate, err := tls.LoadX509KeyPair(config.CertificateFile, config.PrivateKeyFile)
	if err != nil {
		return nil, ErrInvalidServerConfig
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}, nil
}

// Handle registers a protected route. Workspace routes use {workspaceId}.
func (s *Server) Handle(pattern string, permission Permission, handler http.Handler) {
	s.mux.Handle(pattern, s.authorizer.Require(permission, s.limits.wrap(handler)))
}

func (s *Server) HandleWorkspaceList(handler http.Handler) {
	s.mux.Handle("GET /api/v1/workspaces", s.authorizer.RequireWorkspaceList(s.limits.wrap(handler)))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) ListenAndServe() error {
	if s.http.TLSConfig != nil {
		return s.http.ListenAndServeTLS("", "")
	}
	return s.http.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error { return s.http.Shutdown(ctx) }

func (s *Server) run(ctx context.Context, workers *app.JobWorkers, ready func(string) error) error {
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", s.http.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	scheme := "http://"
	if s.http.TLSConfig != nil {
		scheme = "https://"
	}
	if ready != nil {
		if err := ready(scheme + listener.Addr().String()); err != nil {
			return err
		}
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s.http.BaseContext = func(net.Listener) context.Context { return ctx }
	httpDone := make(chan error, 1)
	go func() {
		var err error
		if s.http.TLSConfig != nil {
			err = s.http.ServeTLS(listener, "", "")
		} else {
			err = s.http.Serve(listener)
		}
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		httpDone <- err
		stop()
	}()
	workersDone := make(chan error, 1)
	go func() {
		workersDone <- workers.Run(ctx)
		stop()
	}()

	<-ctx.Done()
	shutdownErr := s.Shutdown(context.Background())
	return errors.Join(shutdownErr, <-httpDone, <-workersDone)
}
