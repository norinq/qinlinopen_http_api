package qinlin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

type api struct {
	client     client
	mu         sync.Mutex
	cached     []Door
	validUntil time.Time
	opening    sync.Mutex
	refreshing *refresh
	invalid    bool
}

type refresh struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

type requestLog struct {
	http.ResponseWriter
	status        int
	cache, reason string
}

func (w *requestLog) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *requestLog) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func NewHandler(session Session, token string, transport http.RoundTripper) http.Handler {
	_, h := newAPI(session, token, transport)
	return h
}

func newAPI(session Session, token string, transport http.RoundTripper) (*api, http.Handler) {
	a := &api{client: client{session, &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /doors", a.list)
	mux.HandleFunc("POST /open", a.open)
	return a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		record := &requestLog{ResponseWriter: w, status: 200, cache: "-", reason: "-"}
		w = record
		path := r.URL.Path
		if path != "/doors" && path != "/open" {
			path = "unknown"
		}
		defer func() {
			log.Printf("method=%q path=%s status=%d duration=%s cache=%s error=%s", r.Method, path, record.status, time.Since(start), record.cache, record.reason)
		}()
		w.Header().Set("Cache-Control", "no-store")
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			reply(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// invalidateLocked also prevents a concurrent refresh from restoring stale data.
func (a *api) invalidateLocked() {
	if a.refreshing != nil {
		a.refreshing.cancel()
	}
	a.invalid = true
	a.cached = nil
	a.validUntil = time.Time{}
}

func (a *api) refreshDoors(ctx context.Context, f *refresh) {
	defer f.cancel()
	doors, err := a.client.doors(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == expired || a.invalid || a.client.session.expired() {
		a.invalidateLocked()
		err = expired
	} else if err == nil {
		a.cached = doors
		a.validUntil = time.Now().Add(5 * time.Minute)
	}
	f.err = err
	a.refreshing = nil
	close(f.done)
}

func (a *api) load(ctx context.Context, record *requestLog) ([]Door, error) {
	if ctx.Err() != nil {
		return nil, failed
	}
	a.mu.Lock()
	if a.invalid || a.client.session.expired() {
		a.invalidateLocked()
		a.mu.Unlock()
		return nil, expired
	}
	if time.Now().Before(a.validUntil) {
		record.cache = "hit"
		doors := a.cached
		a.mu.Unlock()
		return doors, nil
	}
	f := a.refreshing
	if f == nil {
		record.cache = "miss"
		// A single waiter may disconnect while other requests still need the list.
		refreshCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		f = &refresh{done: make(chan struct{}), cancel: cancel}
		a.refreshing = f
		go a.refreshDoors(refreshCtx, f)
	} else {
		record.cache = "wait"
	}
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, failed
	case <-f.done:
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.invalid || a.client.session.expired() {
			return nil, expired
		}
		return a.cached, f.err
	}
}

func (a *api) upstreamError(w http.ResponseWriter, err error) {
	if err == expired {
		a.mu.Lock()
		a.invalidateLocked()
		a.mu.Unlock()
	}
	w.(*requestLog).reason = err.Error()
	reply(w, 502, map[string]string{"error": err.Error()})
}

func (a *api) doors(w http.ResponseWriter, r *http.Request) ([]Door, bool) {
	doors, err := a.load(r.Context(), w.(*requestLog))
	if err != nil {
		a.upstreamError(w, err)
		return nil, false
	}
	return doors, true
}

func (a *api) list(w http.ResponseWriter, r *http.Request) {
	if doors, ok := a.doors(w, r); ok {
		reply(w, 200, map[string][]Door{"doors": doors})
	}
}

// Each request field must occur exactly once. Struct decoding would
// silently accept duplicate keys and case-insensitive aliases.
func readFields(w http.ResponseWriter, r *http.Request, fields map[string]*string) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		target := fields[key]
		if err != nil || !ok || target == nil {
			return false
		}
		value, err := d.Token()
		text, ok := value.(string)
		if err != nil || !ok || strings.TrimSpace(text) == "" {
			return false
		}
		*target = text
		delete(fields, key)
	}
	tok, err := d.Token()
	return err == nil && tok == json.Delim('}') && len(fields) == 0 && d.Decode(new(any)) == io.EOF
}

func (a *api) open(w http.ResponseWriter, r *http.Request) {
	var community, doorID string
	if !readFields(w, r, map[string]*string{"communityId": &community, "doorControlId": &doorID}) {
		reply(w, 400, map[string]string{"error": "invalid_door"})
		return
	}
	if !a.opening.TryLock() {
		reply(w, 409, map[string]string{"error": "open_in_progress"})
		return
	}
	defer a.opening.Unlock()
	doors, ok := a.doors(w, r)
	if !ok {
		return
	}
	for _, door := range doors {
		if door.Community == community && door.ID == doorID {
			if err := a.client.open(r.Context(), door.Community, door.ID); err != nil {
				a.upstreamError(w, err)
				return
			}
			reply(w, 200, map[string]bool{"opened": true})
			return
		}
	}
	reply(w, 404, map[string]string{"error": "door_not_found"})
}
