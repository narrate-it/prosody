package provider

import "context"

// Provider binds one Client to one cumulative Ledger. Every paid call is
// admitted against the remaining budget before dispatch and settled after the
// attempt. It is the application-owned BYOK entry point; current authority,
// durable accounting and reconciliation remain the host's obligations.
type Provider struct {
	client *Client
	ledger *Ledger
}

// NewProvider requires a ledger; there is no unbudgeted paid path.
func NewProvider(c *Client, l *Ledger) *Provider {
	return &Provider{client: c, ledger: l}
}

// Client exposes the underlying client for free metadata reads (generation
// cost reconciliation). Paid calls must go through the budgeted methods.
func (p *Provider) Client() *Client { return p.client }

// Rewrite admits, dispatches and settles one condensation request. Budget
// refusal is NotDispatched with ErrBudgetExhausted and makes zero HTTP
// requests. A not-dispatched attempt refunds its reservation; a completed
// response with full usage settles actual cost; anything else charges the
// conservative worst case because the provider may have billed the attempt.
func (p *Provider) Rewrite(ctx context.Context, key string, r RewriteRequest, a Admission) (out RewriteResult, failure error) {
	if err := r.validate(); err != nil {
		out.Outcome, failure = finishAttempt(Outcome{State: NotDispatched}, err)
		return out, failure
	}
	res, err := p.ledger.Admit(a)
	if err != nil {
		out.Outcome, failure = finishAttempt(Outcome{State: NotDispatched}, err)
		return out, failure
	}
	out, failure = p.client.Rewrite(ctx, key, r)
	var rec Record
	switch {
	case out.Outcome.State == NotDispatched:
		rec = res.Release()
	case out.Outcome.State == ResponseReceived && out.PromptTokens > 0 && out.CompletionTokens > 0:
		rec = res.Settle(out.PromptTokens, out.CompletionTokens)
	default:
		rec = res.SettleUnknown()
	}
	out.ChargedTokens, out.ChargedMicroUSD, out.ChargeBasis = rec.Tokens, rec.CostMicroUSD, rec.Basis
	return out, failure
}

// Synthesize admits, dispatches and settles one speech request. Speech
// responses carry no token usage, so a dispatched attempt always charges the
// full conservative reservation, including on success. Only a locally
// not-dispatched attempt refunds.
func (p *Provider) Synthesize(ctx context.Context, key string, r SpeechRequest, a Admission) (out SpeechResult, failure error) {
	if err := r.validate(); err != nil {
		out.Outcome, failure = finishAttempt(Outcome{State: NotDispatched}, err)
		return out, failure
	}
	res, err := p.ledger.Admit(a)
	if err != nil {
		out.Outcome, failure = finishAttempt(Outcome{State: NotDispatched}, err)
		return out, failure
	}
	out, failure = p.client.Synthesize(ctx, key, r)
	var rec Record
	if out.Outcome.State == NotDispatched {
		rec = res.Release()
	} else {
		rec = res.SettleUnknown()
	}
	out.ChargedTokens, out.ChargedMicroUSD, out.ChargeBasis = rec.Tokens, rec.CostMicroUSD, rec.Basis
	return out, failure
}
