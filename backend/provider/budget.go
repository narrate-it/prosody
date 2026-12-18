package provider

import (
	"errors"
	"fmt"
	"sync"
)

// ErrBudgetExhausted refuses dispatch when the remaining cumulative token or
// cost budget cannot cover the worst-case admitted request. It is a local
// refusal: no provider effect occurred and no reservation remains.
var ErrBudgetExhausted = errors.New("provider budget exhausted")

// Bounds keep integer cost arithmetic far from overflow and refuse absurd
// admissions instead of wrapping. Prices are integer micro-USD per million
// tokens, supplied explicitly by the caller from the current catalog; there
// is no guessed or default price.
const (
	MaxAdmissionTokens = 10_000_000
	MaxPriceMicroUSD   = 1_000_000_000 // $1000 per million tokens
	microPerUnit       = 1_000_000
)

// Price is the explicit current per-token price of the selected model.
// Zero is a valid explicit free price; negative values are refused.
type Price struct {
	PromptMicroUSDPerMillion     int64
	CompletionMicroUSDPerMillion int64
}

func (p Price) valid() bool {
	return p.PromptMicroUSDPerMillion >= 0 && p.PromptMicroUSDPerMillion <= MaxPriceMicroUSD &&
		p.CompletionMicroUSDPerMillion >= 0 && p.CompletionMicroUSDPerMillion <= MaxPriceMicroUSD
}

// Admission is the caller-owned worst-case estimate for one paid request.
// PromptTokens must count or conservatively upper-bound the complete framed
// prompt; unknown accounting (zero) prevents dispatch. MaxCompletionTokens is
// the request's hard output cap. For speech, where the provider reports no
// token usage, the caller supplies a conservative completion estimate and the
// reservation is always charged in full.
type Admission struct {
	PromptTokens        int
	MaxCompletionTokens int
	Price               Price
}

func (a Admission) worstCase() (tokens int64, microUSD int64, err error) {
	if a.PromptTokens <= 0 || a.MaxCompletionTokens <= 0 ||
		a.PromptTokens > MaxAdmissionTokens || a.MaxCompletionTokens > MaxAdmissionTokens ||
		!a.Price.valid() {
		return 0, 0, errors.New("invalid budget admission")
	}
	tokens = int64(a.PromptTokens) + int64(a.MaxCompletionTokens)
	microUSD = ceilCost(int64(a.PromptTokens), a.Price.PromptMicroUSDPerMillion) +
		ceilCost(int64(a.MaxCompletionTokens), a.Price.CompletionMicroUSDPerMillion)
	return tokens, microUSD, nil
}

func ceilCost(tokens, priceMicroUSDPerMillion int64) int64 {
	return (tokens*priceMicroUSDPerMillion + microPerUnit - 1) / microPerUnit
}

// ChargeBasis records how a settled charge was derived. Reserved charges are
// conservative upper bounds, not provider invoices.
type ChargeBasis string

const (
	// BasisActual settles from complete provider-reported token usage.
	BasisActual ChargeBasis = "actual"
	// BasisReserved charges the full worst-case reservation because actual
	// usage is unknown (speech, missing usage, or a may-have-acted attempt).
	BasisReserved ChargeBasis = "reserved"
	// BasisReleased records a not-dispatched attempt: no charge, no effect.
	BasisReleased ChargeBasis = "released"
)

// Record is one settled ledger entry for caller-owned durable journaling.
// It is accounting evidence for reconciliation, not financial settlement.
type Record struct {
	Seq          int64
	Tokens       int64
	CostMicroUSD int64
	Basis        ChargeBasis
}

// Ledger enforces cumulative token and cost caps across calls, including
// outstanding worst-case reservations. It is safe for concurrent use. The
// caller owns its lifetime (typically one briefing job); it is not a durable
// store and does not survive restarts.
type Ledger struct {
	mu             sync.Mutex
	tokenCap       int64
	costCapMicro   int64
	spentTokens    int64
	spentMicro     int64
	reservedTokens int64
	reservedMicro  int64
	nextSeq        int64
	records        []Record
}

// NewLedger requires positive caps. A zero cap would silently refuse all work.
func NewLedger(tokenCap, costCapMicroUSD int64) (*Ledger, error) {
	if tokenCap <= 0 || costCapMicroUSD <= 0 {
		return nil, errors.New("budget caps must be positive")
	}
	return &Ledger{tokenCap: tokenCap, costCapMicro: costCapMicroUSD}, nil
}

// Reservation holds the worst-case allowance for one in-flight attempt.
// Exactly one of Settle, SettleUnknown or Release must be called; later
// calls are no-ops so a deferred cleanup cannot double-charge.
type Reservation struct {
	ledger          *Ledger
	tokens          int64
	micro           int64
	promptPrice     int64
	completionPrice int64
	done            bool
}

// Admit reserves the worst-case cost of one request or refuses dispatch.
func (l *Ledger) Admit(a Admission) (*Reservation, error) {
	tokens, micro, err := a.worstCase()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.spentTokens+l.reservedTokens+tokens > l.tokenCap ||
		l.spentMicro+l.reservedMicro+micro > l.costCapMicro {
		return nil, fmt.Errorf("%w: need %d tokens / %d micro-USD, remaining %d tokens / %d micro-USD",
			ErrBudgetExhausted, tokens, micro,
			l.tokenCap-l.spentTokens-l.reservedTokens, l.costCapMicro-l.spentMicro-l.reservedMicro)
	}
	l.reservedTokens += tokens
	l.reservedMicro += micro
	return &Reservation{ledger: l, tokens: tokens, micro: micro,
		promptPrice: a.Price.PromptMicroUSDPerMillion, completionPrice: a.Price.CompletionMicroUSDPerMillion}, nil
}

// Settle charges complete provider-reported usage. If actual usage exceeds
// the reservation (provider accounting surprise), the actual amount is still
// charged and later admissions refuse; the ledger never hides an overage.
func (r *Reservation) Settle(promptTokens, completionTokens int) Record {
	r.ledger.mu.Lock()
	defer r.ledger.mu.Unlock()
	if r.done {
		return Record{}
	}
	r.done = true
	if promptTokens <= 0 || completionTokens <= 0 || promptTokens > MaxAdmissionTokens || completionTokens > MaxAdmissionTokens {
		return r.settleLocked(r.tokens, r.micro, BasisReserved)
	}
	return r.settleLocked(int64(promptTokens)+int64(completionTokens),
		ceilCost(int64(promptTokens), r.promptPrice)+ceilCost(int64(completionTokens), r.completionPrice), BasisActual)
}

// SettleUnknown charges the full reservation: the attempt may have been
// billed and actual usage is unavailable.
func (r *Reservation) SettleUnknown() Record {
	r.ledger.mu.Lock()
	defer r.ledger.mu.Unlock()
	if r.done {
		return Record{}
	}
	r.done = true
	return r.settleLocked(r.tokens, r.micro, BasisReserved)
}

// Release refunds the reservation for a not-dispatched attempt.
func (r *Reservation) Release() Record {
	r.ledger.mu.Lock()
	defer r.ledger.mu.Unlock()
	if r.done {
		return Record{}
	}
	r.done = true
	r.ledger.reservedTokens -= r.tokens
	r.ledger.reservedMicro -= r.micro
	return r.recordLocked(0, 0, BasisReleased)
}

func (r *Reservation) settleLocked(tokens, micro int64, basis ChargeBasis) Record {
	r.ledger.reservedTokens -= r.tokens
	r.ledger.reservedMicro -= r.micro
	r.ledger.spentTokens += tokens
	r.ledger.spentMicro += micro
	return r.recordLocked(tokens, micro, basis)
}

func (r *Reservation) recordLocked(tokens, micro int64, basis ChargeBasis) Record {
	r.ledger.nextSeq++
	rec := Record{Seq: r.ledger.nextSeq, Tokens: tokens, CostMicroUSD: micro, Basis: basis}
	r.ledger.records = append(r.ledger.records, rec)
	return rec
}

// Spent reports settled cumulative usage; outstanding reservations are not
// included because they are not yet charges.
func (l *Ledger) Spent() (tokens, costMicroUSD int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.spentTokens, l.spentMicro
}

// Records returns a copy of the settled journal for durable caller-owned
// reconciliation.
func (l *Ledger) Records() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Record(nil), l.records...)
}
