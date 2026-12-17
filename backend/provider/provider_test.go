package provider

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func goodAdmission() Admission {
	return Admission{PromptTokens: 100, MaxCompletionTokens: 64, Price: testPrice()}
}

func TestBudgetedRewriteRefusalMakesZeroRequests(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	l, _ := NewLedger(50, 1000000) // smaller than the 164-token worst case
	p := NewProvider(c, l)
	out, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), goodAdmission())
	if !errors.Is(err, ErrBudgetExhausted) || out.Outcome.State != NotDispatched {
		t.Fatalf("expected not-dispatched budget refusal, got %+v / %v", out, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("budget refusal made %d requests", requests.Load())
	}
	if tokens, micro := l.Spent(); tokens != 0 || micro != 0 {
		t.Fatalf("refusal charged: %d %d", tokens, micro)
	}
}

func TestBudgetedRewriteInvalidRequestConsumesNoBudget(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	l, _ := NewLedger(164, 1000000)
	p := NewProvider(c, l)
	bad := goodRewrite()
	bad.Source = ""
	if _, err := p.Rewrite(context.Background(), fixtureKey, bad, goodAdmission()); err == nil {
		t.Fatal("expected invalid-request refusal")
	}
	// The full budget must still be available for a valid request.
	if _, err := l.Admit(goodAdmission()); err != nil {
		t.Fatalf("invalid request consumed budget: %v", err)
	}
}

func TestBudgetedRewriteSuccessSettlesActualUsage(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okRewriteBody("briefing text")))
	})
	l, _ := NewLedger(100000, 100000)
	p := NewProvider(c, l)
	out, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), goodAdmission())
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	// ceil(11*150000/1e6)=2 + ceil(7*600000/1e6)=5 => 7 micro, 18 tokens.
	if out.ChargeBasis != BasisActual || out.ChargedTokens != 18 || out.ChargedMicroUSD != 7 {
		t.Fatalf("unexpected charge: %+v", out)
	}
	if tokens, micro := l.Spent(); tokens != 18 || micro != 7 {
		t.Fatalf("ledger mismatch: %d %d", tokens, micro)
	}
}

func TestBudgetedRewriteMissingUsageChargesReserved(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"gen-1","choices":[{"message":{"content":"text"},"finish_reason":"stop"}]}`))
	})
	l, _ := NewLedger(100000, 100000)
	p := NewProvider(c, l)
	out, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), goodAdmission())
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	if out.ChargeBasis != BasisReserved || out.ChargedTokens != 164 {
		t.Fatalf("expected conservative reserved charge, got %+v", out)
	}
}

func TestBudgetedRewriteHTTPFailureChargesReserved(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	l, _ := NewLedger(100000, 100000)
	p := NewProvider(c, l)
	out, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), goodAdmission())
	if err == nil || out.Outcome.State != MayHaveActed {
		t.Fatalf("expected may-have-acted failure, got %+v / %v", out, err)
	}
	if out.ChargeBasis != BasisReserved || out.ChargedTokens != 164 {
		t.Fatalf("may-have-acted must stay charged, got %+v", out)
	}
}

func TestBudgetedRewriteNotDispatchedRefundsReservation(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	l, _ := NewLedger(164, 1000000)
	p := NewProvider(c, l)
	out, err := p.Rewrite(context.Background(), "", goodRewrite(), goodAdmission())
	if err == nil || out.Outcome.State != NotDispatched {
		t.Fatalf("expected credential refusal, got %+v / %v", out, err)
	}
	if out.ChargeBasis != BasisReleased || out.ChargedMicroUSD != 0 {
		t.Fatalf("expected released charge, got %+v", out)
	}
	if _, err := l.Admit(goodAdmission()); err != nil {
		t.Fatalf("reservation not refunded: %v", err)
	}
}

func TestBudgetExhaustsAcrossCalls(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(okRewriteBody("text")))
	})
	// Two worst cases fit (2*164=328); actual spend is 18 tokens per call,
	// but the cost cap admits exactly two worst cases: ceil(100*.15)=15 +
	// ceil(64*.6)=39 => 54 micro each; cap 108.
	l, _ := NewLedger(100000, 108)
	p := NewProvider(c, l)
	for i := 0; i < 2; i++ {
		if _, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), goodAdmission()); err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
	}
	// Actual spend is 14 micro; a third worst case (54) still fits under 108.
	// Force exhaustion with a larger admission instead.
	big := Admission{PromptTokens: 1000, MaxCompletionTokens: 1000, Price: testPrice()}
	if _, err := p.Rewrite(context.Background(), fixtureKey, goodRewrite(), big); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected exhaustion, got %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("expected exactly two paid requests, got %d", requests.Load())
	}
}

func TestBudgetedSynthesizeAlwaysChargesReservedOnDispatch(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte{0x49, 0x44, 0x33})
	})
	l, _ := NewLedger(100000, 100000)
	p := NewProvider(c, l)
	a := Admission{PromptTokens: 200, MaxCompletionTokens: 2000, Price: Price{PromptMicroUSDPerMillion: 15000000, CompletionMicroUSDPerMillion: 15000000}}
	out, err := p.Synthesize(context.Background(), fixtureKey, SpeechRequest{Model: "m", Voice: "v", Text: "hello"}, a)
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	// ceil(200*15e6/1e6)=3000 + ceil(2000*15e6/1e6)=30000 => 33000 micro.
	if out.ChargeBasis != BasisReserved || out.ChargedMicroUSD != 33000 || out.ChargedTokens != 2200 {
		t.Fatalf("expected full reserved charge for speech, got %+v", out)
	}
}

func TestBudgetedSynthesizeRefusalAndRefund(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	l, _ := NewLedger(10, 10)
	p := NewProvider(c, l)
	a := Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()}
	if _, err := p.Synthesize(context.Background(), fixtureKey, SpeechRequest{Model: "m", Voice: "v", Text: "t"}, a); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected budget refusal, got %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("refusal made %d requests", requests.Load())
	}
	l2, _ := NewLedger(200, 1000000)
	p2 := NewProvider(c, l2)
	out, err := p2.Synthesize(context.Background(), "", SpeechRequest{Model: "m", Voice: "v", Text: "t"}, a)
	if err == nil || out.Outcome.State != NotDispatched || out.ChargeBasis != BasisReleased {
		t.Fatalf("expected released not-dispatched attempt, got %+v / %v", out, err)
	}
	if _, err := l2.Admit(a); err != nil {
		t.Fatalf("speech refusal did not refund: %v", err)
	}
}
