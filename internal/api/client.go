package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 16 << 20

var (
	ErrInvalidConnection = errors.New("invalid remote connection configuration")
	ErrRemoteTransport   = errors.New("could not reach the NetState server")
	responseCodePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)
)

// Client connects to a single configured server and never follows redirects.
type Client struct {
	origin *url.URL
	http   *http.Client
	token  string
}

func NewClient(address, tokenFile, caFile string) (*Client, error) {
	origin, err := url.Parse(address)
	if err != nil || origin.Hostname() == "" || origin.User != nil || origin.ForceQuery ||
		origin.RawQuery != "" || strings.Contains(address, "#") ||
		origin.RawPath != "" || (origin.Path != "" && origin.Path != "/") {
		return nil, fmt.Errorf("%w: use a server URL such as https://netstate.example:8443", ErrInvalidConnection)
	}
	if port := origin.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return nil, fmt.Errorf("%w: use a valid server port", ErrInvalidConnection)
		}
	}
	if origin.Scheme != "https" {
		ip, err := netip.ParseAddr(origin.Hostname())
		if origin.Scheme != "http" || err != nil || ip.Zone() != "" || !ip.Unmap().IsLoopback() || caFile != "" {
			return nil, fmt.Errorf("%w: HTTPS is required except for a literal loopback address", ErrInvalidConnection)
		}
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := readClientFile(caFile, 1<<20, false)
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%w: check the PEM CA file", ErrInvalidConnection)
		}
		tlsConfig.RootCAs = roots
	}
	raw, err := readClientFile(tokenFile, 64, true)
	if err != nil {
		return nil, fmt.Errorf("%w: use a private regular token file with mode 0600", ErrInvalidConnection)
	}
	defer clear(raw)
	token := bytes.TrimSpace(raw)
	var secret [32]byte
	decoded, err := tokenEncoding.Decode(secret[:], token)
	clear(secret[:])
	if err != nil || decoded != len(secret) || len(token) != tokenEncoding.EncodedLen(len(secret)) {
		return nil, fmt.Errorf("%w: the token file must contain one unpadded base64url token", ErrInvalidConnection)
	}
	transport := &http.Transport{
		TLSClientConfig:       tlsConfig,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	return &Client{
		origin: origin, token: string(token),
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func readClientFile(path string, limit int64, private bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrInvalidConnection
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalidConnection
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || (private && opened.Mode().Perm()&0077 != 0) {
		return nil, ErrInvalidConnection
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		clear(data)
		return nil, ErrInvalidConnection
	}
	return data, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

// RemoteError describes a rejected API call without exposing arbitrary response text.
type RemoteError struct {
	Status        int
	Code          string
	CorrelationID string
	RetryAfter    time.Duration
}

func (e *RemoteError) Error() string {
	message := fmt.Sprintf("server returned HTTP %d", e.Status)
	if e.Code != "" {
		message += " (" + e.Code + ")"
	}
	if e.CorrelationID != "" {
		message += ", correlation ID " + e.CorrelationID
	}
	return message
}

// Request sends a single JSON request to a route below /api/v1.
func (c *Client) Request(ctx context.Context, method, route string, query url.Values, key string, body any) (json.RawMessage, error) {
	var content []byte
	if body != nil {
		var err error
		content, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	endpoint := *c.origin
	endpoint.Path = "/api/v1/" + route
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bytes.NewReader(content))
	if err != nil {
		return nil, ErrInvalidConnection
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var certificateError *tls.CertificateVerificationError
		if errors.As(err, &certificateError) {
			return nil, fmt.Errorf("%w: TLS certificate verification failed", ErrRemoteTransport)
		}
		return nil, ErrRemoteTransport
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return nil, fmt.Errorf("%w: incomplete or oversized response", ErrRemoteTransport)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		rejection := &RemoteError{Status: response.StatusCode}
		var failure problem
		if json.Unmarshal(data, &failure) == nil {
			if responseCodePattern.MatchString(failure.Code) {
				rejection.Code = failure.Code
			}
			if validWorkspaceID(failure.CorrelationID) {
				rejection.CorrelationID = failure.CorrelationID
			}
		}
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 && seconds <= 60 {
			rejection.RetryAfter = time.Duration(seconds) * time.Second
		}
		return nil, rejection
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("%w: expected JSON", ErrRemoteTransport)
	}
	return json.RawMessage(data), nil
}
