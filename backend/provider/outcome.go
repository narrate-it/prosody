// Package provider is the application-owned BYOK OpenRouter provider module.
// It makes at most one bounded paid request per call, admits every request
// against an explicit cumulative token/cost budget, validates usable output,
// and stores accepted artifacts durably. It supplies no scheduler, no retry
// loop, no native authority and no financial settlement proof; durable
// accounting/reconciliation and pipeline integration remain AMOS-owned and
// await the public B/C handoff.
package provider

import "errors"

// AttemptState classifies what a failed or completed attempt may have done.
// The semantics match the paid-attempt observation contract: a transport
// handoff followed by any failure may have been billed and must be reconciled
// before another paid attempt.
type AttemptState string

const (
	// NotDispatched means local validation, budget refusal or cancellation
	// stopped the call before HTTP handoff. No provider effect occurred.
	NotDispatched AttemptState = "not_dispatched"
	// ResponseReceived means a complete successful HTTP response was read.
	// It is not proof of generation success or billing finality.
	ResponseReceived AttemptState = "response_received"
	// MayHaveActed means transport handoff happened but the outcome is
	// unknown (transport/read/limit/HTTP failure). Reconcile before retrying.
	MayHaveActed AttemptState = "may_have_acted"
)

// Outcome is the typed observation of one attempt. References and token
// counts survive output rejection; empty values are not evidence of no effect.
type Outcome struct {
	State            AttemptState
	RequestID        string
	GenerationID     string
	PromptTokens     int
	CompletionTokens int
}

// AttemptError renders only a known state label. The wrapped cause keeps its
// identity for errors.Is/errors.As but must not be logged: it may contain
// transport detail. The provider credential is never part of any error.
type AttemptError struct {
	Outcome Outcome
	Cause   error
}

func (e *AttemptError) Error() string {
	return "provider attempt failed (state " + string(e.Outcome.State) + ")"
}

func (e *AttemptError) Unwrap() error { return e.Cause }

// finishAttempt binds the final observation to any failure. A nil failure
// returns the outcome unchanged.
func finishAttempt(out Outcome, failure error) (Outcome, error) {
	if failure == nil {
		return out, nil
	}
	var typed *AttemptError
	if errors.As(failure, &typed) {
		typed.Outcome = out
		return out, typed
	}
	return out, &AttemptError{Outcome: out, Cause: failure}
}
