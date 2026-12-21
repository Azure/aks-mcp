package gadgetops

import (
	"context"
	"errors"
	"testing"
)

func TestCaptureCompletionDistinguishesDeadlinesAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		contextErr error
		runErr     error
		stopped    bool
		partial    bool
		state      SessionState
		code       string
	}{
		{"clean end", nil, nil, false, false, SessionCompleted, ""},
		{"service deadline", context.DeadlineExceeded, nil, false, false, SessionFailed, "capture_timeout"},
		{"collector deadline wins race", nil, context.DeadlineExceeded, false, false, SessionFailed, "capture_timeout"},
		{"upstream failure", nil, errors.New("remote error"), false, false, SessionFailed, "upstream_unavailable"},
		{"record cap", context.Canceled, context.Canceled, false, true, SessionCompleted, ""},
		{"explicit stop", context.Canceled, context.Canceled, true, false, SessionStopped, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &session{snapshot: SessionSnapshot{State: SessionRunning, Partial: tc.partial}, stopRequested: tc.stopped}
			s.finishRun(tc.contextErr, tc.runErr)
			v := s.view()
			if v.State != tc.state || v.ErrorCode != tc.code || v.Partial != tc.partial || v.FinishedAt == nil {
				t.Fatalf("unexpected capture outcome: %+v", v)
			}
			if tc.state == SessionFailed && !snapshotResult(v).Partial {
				t.Fatal("failed capture must report incomplete results")
			}
		})
	}
}
