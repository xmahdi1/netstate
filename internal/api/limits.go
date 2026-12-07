package api

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	maxRequestBytes   = 1 << 20
	requestsPerMinute = 60
	maxActiveRequests = 32
)

type requestWindow struct {
	end   time.Time
	count int
}

type requestLimits struct {
	mu      sync.Mutex
	windows map[string]requestWindow
	active  chan struct{}
	now     func() time.Time
}

func newRequestLimits() *requestLimits {
	return &requestLimits{
		windows: make(map[string]requestWindow),
		active:  make(chan struct{}, maxActiveRequests),
		now:     time.Now,
	}
}

func (l *requestLimits) delay(actor string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	window := l.windows[actor]
	if !now.Before(window.end) {
		window = requestWindow{end: now.Add(time.Minute)}
	}
	if window.count >= requestsPerMinute {
		return window.end.Sub(now)
	}
	window.count++
	l.windows[actor] = window
	return 0
}

func (l *requestLimits) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		correlation := CorrelationID(r.Context())
		actor, ok := PrincipalFrom(r.Context())
		if !ok {
			writeProblem(w, newCorrelationID(), http.StatusForbidden, "forbidden")
			return
		}
		if delay := l.delay(actor.ID()); delay > 0 {
			writeRateLimit(w, correlation, delay)
			return
		}
		select {
		case l.active <- struct{}{}:
			defer func() { <-l.active }()
		default:
			writeRateLimit(w, correlation, time.Second)
			return
		}
		if limitedBody(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

func writeRateLimit(w http.ResponseWriter, correlation string, delay time.Duration) {
	seconds := int((delay + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeProblem(w, correlation, http.StatusTooManyRequests, "rate_limited")
}

func limitedBody(w http.ResponseWriter, r *http.Request) bool {
	correlation := CorrelationID(r.Context())
	if r.ContentLength > maxRequestBytes {
		writeProblem(w, correlation, http.StatusRequestEntityTooLarge, "request_too_large")
		return false
	}
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	limited := http.MaxBytesReader(w, r.Body, maxRequestBytes)
	data, err := io.ReadAll(limited)
	_ = limited.Close()
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeProblem(w, correlation, http.StatusRequestEntityTooLarge, "request_too_large")
		} else {
			writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		}
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return true
}

// DecodeRequest validates JSON before a handler uses data from the request.
func DecodeRequest(w http.ResponseWriter, r *http.Request, destination any) bool {
	correlation := CorrelationID(r.Context())
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeProblem(w, correlation, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return false
	}
	if !decodeObject(r.Body, destination) {
		writeProblem(w, correlation, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}

func decodeObject(body io.Reader, destination any) bool {
	if body == nil {
		return false
	}
	decoder := jsontext.NewDecoder(body)
	if decoder.PeekKind() != '{' || json.UnmarshalDecode(decoder, destination, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	_, err := decoder.ReadToken()
	return errors.Is(err, io.EOF)
}
