package api

import (
	"errors"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/apierr"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
)

// Of an error from a source only a *sources.Error's code is an answer; any other error stays an error (a 500 that says
// nothing of it, and a log line with its type only), however it is worded.
func TestOnlyASourcesErrorBecomesAnAnswer(t *testing.T) {
	var answer *apierr.Error
	if !errors.As(tried(&sources.Error{Code: sources.CodeAuth}), &answer) || answer.Status != 422 || answer.Detail != "source_auth" {
		t.Errorf("a source's error: %+v", answer)
	}
	secret := errors.New("Get https://calendar.example.com/private-s3cr3t/basic.ics: dial tcp: refused")
	if got := tried(secret); errors.As(got, &answer) || got != secret {
		t.Errorf("another error became an answer: %v", got)
	}
	if got := tried(sources.ErrSourceGone); !errors.As(got, &answer) || answer.Status != 404 || answer.Detail != "not_found" {
		t.Errorf("a source that is gone: %v", got)
	}
}
