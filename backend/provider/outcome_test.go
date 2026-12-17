package provider

import (
	"errors"
	"strings"
	"testing"
)

func TestAttemptErrorRendersOnlyStateLabel(t *testing.T) {
	cause := errors.New("secret transport detail with credential material")
	out, err := finishAttempt(Outcome{State: MayHaveActed, RequestID: "req-1"}, cause)
	if out.State != MayHaveActed || out.RequestID != "req-1" {
		t.Fatalf("outcome not preserved: %+v", out)
	}
	var typed *AttemptError
	if !errors.As(err, &typed) {
		t.Fatalf("expected AttemptError, got %T", err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "credential") {
		t.Fatalf("rendered error leaks cause detail: %q", err.Error())
	}
	if !strings.Contains(err.Error(), string(MayHaveActed)) {
		t.Fatalf("rendered error missing state label: %q", err.Error())
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause identity lost")
	}
}

func TestFinishAttemptNilFailureKeepsOutcome(t *testing.T) {
	out, err := finishAttempt(Outcome{State: ResponseReceived}, nil)
	if err != nil || out.State != ResponseReceived {
		t.Fatalf("unexpected (%+v, %v)", out, err)
	}
}

func TestFinishAttemptRebindsExistingTypedError(t *testing.T) {
	original := &AttemptError{Outcome: Outcome{State: NotDispatched}, Cause: errors.New("cause")}
	out, err := finishAttempt(Outcome{State: MayHaveActed, GenerationID: "gen-1"}, original)
	if err != error(original) {
		t.Fatal("typed error identity not preserved")
	}
	if out.State != MayHaveActed || original.Outcome.GenerationID != "gen-1" {
		t.Fatalf("outcome not rebound: %+v / %+v", out, original.Outcome)
	}
}
