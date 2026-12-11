package gadgetops

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"
)

const (
	maxSessions       = 16
	maxRecords        = 1000
	maxBytes          = 256 << 10
	sessionRetention  = 10 * time.Minute
	captureDrainGrace = 5 * time.Second
)

type SessionState string

const (
	SessionRunning   SessionState = "running"
	SessionCompleted SessionState = "completed"
	SessionStopped   SessionState = "stopped"
	SessionFailed    SessionState = "failed"
)

type SessionSnapshot struct {
	SessionID  string           `json:"session_id"`
	Cluster    string           `json:"cluster"`
	Namespace  string           `json:"namespace,omitempty"`
	GadgetName string           `json:"gadget_name"`
	State      SessionState     `json:"state"`
	Records    []map[string]any `json:"records"`
	Partial    bool             `json:"partial"`
	ErrorCode  string           `json:"error_code,omitempty"`
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
}
type session struct {
	events            []json.RawMessage
	stopRequested     bool
	mu                sync.Mutex
	snapshot          SessionSnapshot
	cancel            context.CancelFunc
	prepared          PreparedCapture
	closeOnce         sync.Once
	bytes, maxRecords int
	retireAt          time.Time
	done              chan struct{}
}

func (s *session) id() string    { return s.snapshot.SessionID }
func (s *session) closeCapture() { s.closeOnce.Do(func() { _ = s.prepared.Close() }) }
func (s *session) stop() {
	s.mu.Lock()
	s.stopRequested = true
	s.mu.Unlock()
	s.cancel()
	s.closeCapture()
}
func (s *session) add(raw json.RawMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot.State != SessionRunning {
		return
	}
	if len(s.events) >= s.maxRecords || s.bytes+len(raw) > maxBytes {
		s.snapshot.Partial = true
		s.cancel()
		return
	}
	s.events = append(s.events, append(json.RawMessage(nil), raw...))
	s.bytes += len(raw)
	if len(s.events) >= s.maxRecords {
		s.snapshot.Partial = true
		s.cancel()
	}
}
func (s *session) finish(state SessionState, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot.State != SessionRunning {
		return
	}
	now := time.Now().UTC()
	if s.stopRequested {
		state = SessionStopped
	}
	s.snapshot.State = state
	s.snapshot.ErrorCode = code
	s.snapshot.FinishedAt = &now
	s.retireAt = now.Add(sessionRetention)
}
func (s *session) view() SessionSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.snapshot
	v.Records = make([]map[string]any, len(s.events))
	for i, raw := range s.events {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		_ = decoder.Decode(&v.Records[i])
	}
	if v.FinishedAt != nil {
		end := *v.FinishedAt
		v.FinishedAt = &end
	}
	return v
}
