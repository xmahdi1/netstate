package api

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/netip"
	"time"
)

const defaultListen = "127.0.0.1:8080"

var ErrInvalidServerConfig = errors.New("invalid API server configuration")

// ServerConfig comes from the operator. Listen uses a literal IP and port.
type ServerConfig struct {
	Listen          string
	CertificateFile string
	PrivateKeyFile  string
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
	return &Server{http: server, mux: mux, authorizer: authorizer, limits: newRequestLimits()}, nil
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
