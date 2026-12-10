// Package tiktoktest provides local httptest-style in-memory WebCast trackers
// for testing TikTok connectors without dialing live TikTok or EulerStream endpoints.
package tiktoktest

import (
	"context"
	"sync"

	"github.com/mrpoundsign/gotiktoklive"

	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok"
)

// Server is a local in-memory TikTok LiveTracker test server with deterministic live/offline
// state and event injection.
type Server struct {
	mu        sync.Mutex
	closed    bool
	liveUsers map[string]bool
	streams   map[string][]*mockStream
}

type mockStream struct {
	mu       sync.Mutex
	ch       chan gotiktoklive.Event
	closed   bool
	closeFn  func()
}

// NewServer creates and returns a new local TikTok test server with all users initially offline.
func NewServer() *Server {
	return &Server{
		liveUsers: make(map[string]bool),
		streams:   make(map[string][]*mockStream),
	}
}

// Close closes all active event streams created by this test server.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	var toClose []*mockStream
	for _, list := range s.streams {
		toClose = append(toClose, list...)
	}
	s.streams = make(map[string][]*mockStream)
	s.mu.Unlock()

	for _, st := range toClose {
		st.close()
	}
}

// Bind wires a tiktok.Connector to use this local test server.
func (s *Server) Bind(conn *tiktok.Connector) {
	if conn == nil {
		return
	}
	conn.SetLiveTracker(s)
}

// SetLive marks username as live or offline for CheckLiveUser and TrackUser calls.
func (s *Server) SetLive(username string, live bool) {
	clean := tiktok.NormalizeUsername(username)
	if clean == "" {
		return
	}
	s.mu.Lock()
	if live {
		s.liveUsers[clean] = true
	} else {
		delete(s.liveUsers, clean)
		for _, st := range s.streams[clean] {
			st.close()
		}
		delete(s.streams, clean)
	}
	s.mu.Unlock()
}

// IsLive reports whether username is currently marked live on this test server.
func (s *Server) IsLive(username string) bool {
	clean := tiktok.NormalizeUsername(username)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveUsers[clean]
}

// CheckLiveUser implements tiktok.LiveTracker.
func (s *Server) CheckLiveUser(ctx context.Context, username string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	return s.IsLive(username), nil
}

// TrackUser implements tiktok.LiveTracker.
func (s *Server) TrackUser(username string) (<-chan gotiktoklive.Event, func(), error) {
	clean := tiktok.NormalizeUsername(username)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.liveUsers[clean] {
		return nil, nil, tiktok.ErrStreamNotLive
	}
	st := &mockStream{
		ch: make(chan gotiktoklive.Event, 32),
	}
	st.closeFn = func() {
		st.close()
	}
	s.streams[clean] = append(s.streams[clean], st)
	return st.ch, st.closeFn, nil
}

// SendEvent delivers ev to all active tracked streams for username, returning true if at least one stream received it.
func (s *Server) SendEvent(username string, ev gotiktoklive.Event) bool {
	clean := tiktok.NormalizeUsername(username)
	s.mu.Lock()
	list := append([]*mockStream(nil), s.streams[clean]...)
	s.mu.Unlock()

	delivered := false
	for _, st := range list {
		if st.send(ev) {
			delivered = true
		}
	}
	return delivered
}

func (st *mockStream) send(ev gotiktoklive.Event) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return false
	}
	select {
	case st.ch <- ev:
		return true
	default:
		return false
	}
}

func (st *mockStream) close() {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	st.closed = true
	close(st.ch)
	st.mu.Unlock()
}
