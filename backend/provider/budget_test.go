package provider

import (
	"errors"
	"sync"
	"testing"
)

func testPrice() Price {
	return Price{PromptMicroUSDPerMillion: 150000, CompletionMicroUSDPerMillion: 600000}
}

func TestNewLedgerRefusesNonPositiveCaps(t *testing.T) {
	for _, caps := range [][2]int64{{0, 1}, {1, 0}, {-1, 1}, {1, -1}} {
		if _, err := NewLedger(caps[0], caps[1]); err == nil {
			t.Fatalf("expected refusal for caps %v", caps)
		}
	}
}

func TestAdmitRefusesInvalidEstimates(t *testing.T) {
	l, err := NewLedger(100000, 100000)
	if err != nil {
		t.Fatal(err)
	}
	bad := []Admission{
		{PromptTokens: 0, MaxCompletionTokens: 10, Price: testPrice()},
		{PromptTokens: 10, MaxCompletionTokens: 0, Price: testPrice()},
		{PromptTokens: -1, MaxCompletionTokens: 10, Price: testPrice()},
		{PromptTokens: 10, MaxCompletionTokens: 10, Price: Price{PromptMicroUSDPerMillion: -1}},
		{PromptTokens: 10, MaxCompletionTokens: 10, Price: Price{CompletionMicroUSDPerMillion: maxPriceMicroUSD + 1}},
		{PromptTokens: maxAdmissionTokens + 1, MaxCompletionTokens: 10, Price: testPrice()},
	}
	for i, a := range bad {
		if _, err := l.Admit(a); err == nil {
			t.Fatalf("case %d: expected refusal", i)
		}
	}
	if tokens, micro := l.Spent(); tokens != 0 || micro != 0 {
		t.Fatalf("refused admissions charged: %d %d", tokens, micro)
	}
}

func TestAdmitRefusesTokenExhaustionIncludingReservations(t *testing.T) {
	l, _ := NewLedger(100, 1000000)
	r1, err := l.Admit(Admission{PromptTokens: 40, MaxCompletionTokens: 40, Price: testPrice()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Admit(Admission{PromptTokens: 15, MaxCompletionTokens: 15, Price: testPrice()}); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected exhaustion while 80 tokens reserved, got %v", err)
	}
	r1.Release()
	if _, err := l.Admit(Admission{PromptTokens: 15, MaxCompletionTokens: 15, Price: testPrice()}); err != nil {
		t.Fatalf("released reservation not refunded: %v", err)
	}
}

func TestAdmitRefusesCostExhaustion(t *testing.T) {
	// Worst case: ceil(100*150000/1e6)=15 + ceil(100*600000/1e6)=60 => 75.
	l, _ := NewLedger(100000, 75)
	r, err := l.Admit(Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Admit(Admission{PromptTokens: 1, MaxCompletionTokens: 1, Price: testPrice()}); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected cost exhaustion, got %v", err)
	}
	r.SettleUnknown()
	if tokens, micro := l.Spent(); tokens != 200 || micro != 75 {
		t.Fatalf("reserved settlement wrong: %d tokens %d micro", tokens, micro)
	}
}

func TestSettleActualChargesCeilOfReportedUsage(t *testing.T) {
	l, _ := NewLedger(100000, 100000)
	r, err := l.Admit(Admission{PromptTokens: 1000, MaxCompletionTokens: 1000, Price: testPrice()})
	if err != nil {
		t.Fatal(err)
	}
	// ceil(10*150000/1e6)=2 ; ceil(7*600000/1e6)=5 => 7 micro, 17 tokens.
	rec := r.Settle(10, 7)
	if rec.Basis != BasisActual || rec.Tokens != 17 || rec.CostMicroUSD != 7 {
		t.Fatalf("unexpected record %+v", rec)
	}
	if tokens, micro := l.Spent(); tokens != 17 || micro != 7 {
		t.Fatalf("unexpected spent %d %d", tokens, micro)
	}
	// Reservation fully refunded: the whole cap is available again minus spend.
	if _, err := l.Admit(Admission{PromptTokens: 1000, MaxCompletionTokens: 1000, Price: testPrice()}); err != nil {
		t.Fatalf("reservation not refunded after settle: %v", err)
	}
}

func TestSettleWithMissingUsageFallsBackToReserved(t *testing.T) {
	l, _ := NewLedger(100000, 100000)
	r, _ := l.Admit(Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()})
	rec := r.Settle(0, 0)
	if rec.Basis != BasisReserved || rec.Tokens != 200 || rec.CostMicroUSD != 75 {
		t.Fatalf("expected conservative reserved charge, got %+v", rec)
	}
}

func TestSettleOverageIsChargedAndRefusesLaterAdmission(t *testing.T) {
	l, _ := NewLedger(100000, 75)
	r, _ := l.Admit(Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()})
	// Provider reports more completion tokens than the reservation assumed.
	rec := r.Settle(100, 500)
	if rec.Basis != BasisActual {
		t.Fatalf("expected actual basis, got %+v", rec)
	}
	if _, micro := l.Spent(); micro <= 75 {
		t.Fatalf("overage hidden: %d", micro)
	}
	if _, err := l.Admit(Admission{PromptTokens: 1, MaxCompletionTokens: 1, Price: testPrice()}); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected refusal after overage, got %v", err)
	}
}

func TestReservationSettlesExactlyOnce(t *testing.T) {
	l, _ := NewLedger(100000, 100000)
	r, _ := l.Admit(Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()})
	first := r.Settle(10, 7)
	if first.Basis != BasisActual {
		t.Fatalf("unexpected first record %+v", first)
	}
	if again := r.SettleUnknown(); again.Seq != 0 {
		t.Fatalf("double settlement produced record %+v", again)
	}
	if again := r.Release(); again.Seq != 0 {
		t.Fatalf("release after settle produced record %+v", again)
	}
	if tokens, micro := l.Spent(); tokens != 17 || micro != 7 {
		t.Fatalf("double settlement changed spend: %d %d", tokens, micro)
	}
	if len(l.Records()) != 1 {
		t.Fatalf("expected one journal record, got %d", len(l.Records()))
	}
}

func TestReleaseRecordsZeroCharge(t *testing.T) {
	l, _ := NewLedger(100000, 100000)
	r, _ := l.Admit(Admission{PromptTokens: 100, MaxCompletionTokens: 100, Price: testPrice()})
	rec := r.Release()
	if rec.Basis != BasisReleased || rec.Tokens != 0 || rec.CostMicroUSD != 0 {
		t.Fatalf("unexpected release record %+v", rec)
	}
	if tokens, micro := l.Spent(); tokens != 0 || micro != 0 {
		t.Fatalf("release charged: %d %d", tokens, micro)
	}
}

func TestLedgerRecordsCopyIsCallerOwned(t *testing.T) {
	l, _ := NewLedger(100000, 100000)
	r, _ := l.Admit(Admission{PromptTokens: 10, MaxCompletionTokens: 10, Price: testPrice()})
	r.Release()
	recs := l.Records()
	recs[0].CostMicroUSD = 999
	if l.Records()[0].CostMicroUSD != 0 {
		t.Fatal("journal mutated through returned slice")
	}
}

func TestConcurrentAdmissionsNeverExceedCap(t *testing.T) {
	const capTokens = 1000
	l, _ := NewLedger(capTokens, 100000000)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var admitted int64
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := l.Admit(Admission{PromptTokens: 30, MaxCompletionTokens: 30, Price: testPrice()})
			if err != nil {
				if !errors.Is(err, ErrBudgetExhausted) {
					t.Errorf("unexpected admission error: %v", err)
				}
				return
			}
			mu.Lock()
			admitted += 60
			mu.Unlock()
			r.SettleUnknown()
		}()
	}
	wg.Wait()
	if admitted > capTokens {
		t.Fatalf("admitted %d tokens beyond cap %d", admitted, capTokens)
	}
	if tokens, _ := l.Spent(); tokens != admitted {
		t.Fatalf("settled %d != admitted %d", tokens, admitted)
	}
}
