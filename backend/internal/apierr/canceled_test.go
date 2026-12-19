package apierr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logged
}

// A client that went away mid-request is no error of the app
func TestAClientHangingUpIsNotLoggedAsAnError(t *testing.T) {
	logged := captureLog(t)
	newError(500, "unexpected error occurred", fmt.Errorf("things: user 25: %w", context.Canceled))
	if strings.Contains(logged.String(), "level=ERROR") {
		t.Fatalf("log = %q", logged.String())
	}
}

// A deadline is worth seeing: a slow database or hub
func TestADeadlineIsStillLogged(t *testing.T) {
	logged := captureLog(t)
	newError(500, "unexpected error occurred", fmt.Errorf("hub: %w", context.DeadlineExceeded))
	if !strings.Contains(logged.String(), "level=ERROR") || !strings.Contains(logged.String(), "deadline") {
		t.Fatalf("log = %q", logged.String())
	}
}

// An error's text may carry a calendar's address or a password: the log has its types, never the text
func TestTheLogHasTheTypesOfAnErrorNotItsText(t *testing.T) {
	logged := captureLog(t)
	newError(500, "unexpected error occurred", fmt.Errorf("get https://calendar.example.org/secret-abc: %w", errors.New("boom")))
	for _, leaked := range []string{"calendar.example.org", "secret-abc", "boom"} {
		if strings.Contains(logged.String(), leaked) {
			t.Errorf("the log has %q: %s", leaked, logged.String())
		}
	}
	if !strings.Contains(logged.String(), "*fmt.wrapError") {
		t.Errorf("the log has no error type: %s", logged.String())
	}
}
