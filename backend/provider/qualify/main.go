// Command qualify performs ONE bounded real OpenRouter qualification call for
// the application-owned BYOK provider module. It is operator-run, never part
// of hermetic tests, and refuses to run without an explicit credential in the
// OPENROUTER_API_KEY environment variable. The credential is never printed.
//
// Cost containment: a tiny fixed prompt, a 32-token output cap, an explicit
// caller-supplied price, and a hard cumulative cost ceiling (default $0.02,
// maximum accepted $0.05). After the single paid call it reads the free
// generation-metadata endpoint for the provider's own cost figure and stores
// the accepted text as a durable content-addressed artifact.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/narrate-it/prosody/backend/provider"
)

func main() {
	model := flag.String("model", "openai/gpt-4o-mini", "cheap text model id from the current catalog")
	out := flag.String("out", "", "artifact directory for the durable qualification record (required)")
	maxCost := flag.Int64("max-cost-micro", 20000, "hard cumulative cost ceiling in micro-USD (max 50000)")
	promptPrice := flag.Int64("prompt-price-micro-per-million", 150000, "explicit current prompt price, micro-USD per million tokens")
	completionPrice := flag.Int64("completion-price-micro-per-million", 600000, "explicit current completion price, micro-USD per million tokens")
	flag.Parse()

	if err := run(*model, *out, *maxCost, *promptPrice, *completionPrice); err != nil {
		fmt.Fprintln(os.Stderr, "qualification failed:", err)
		os.Exit(1)
	}
}

func run(model, out string, maxCost, promptPrice, completionPrice int64) error {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		return errors.New("OPENROUTER_API_KEY not present in environment")
	}
	if out == "" {
		return errors.New("-out artifact directory required")
	}
	if maxCost <= 0 || maxCost > 50000 {
		return errors.New("-max-cost-micro must be within (0, 50000] (at most five cents)")
	}
	ledger, err := provider.NewLedger(512, maxCost)
	if err != nil {
		return err
	}
	p := provider.NewProvider(provider.New(), ledger)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	// Fixed tiny probe. 64 prompt tokens is a conservative upper bound for
	// these two short messages plus chat framing; 32 completion tokens is the
	// hard request cap. Worst-case cost at default prices is under 30 micro-USD.
	req := provider.RewriteRequest{
		Model:        model,
		Instructions: "Reply with exactly one word: ready",
		Source:       "qualification probe",
		MaxTokens:    32,
	}
	adm := provider.Admission{
		PromptTokens:        64,
		MaxCompletionTokens: 32,
		Price: provider.Price{
			PromptMicroUSDPerMillion:     promptPrice,
			CompletionMicroUSDPerMillion: completionPrice,
		},
	}
	result, err := p.Rewrite(ctx, key, req, adm)
	if err != nil {
		var typed *provider.AttemptError
		if errors.As(err, &typed) && typed.Cause != nil {
			return fmt.Errorf("%w (cause: %v)", err, typed.Cause)
		}
		return err
	}

	store, err := provider.OpenStore(out)
	if err != nil {
		return err
	}
	digest, err := store.Put(ctx, provider.KindScript, []byte(result.Text), provider.Manifest{
		Model:            model,
		GenerationID:     result.GenerationID,
		RequestID:        result.RequestID,
		PromptTokens:     result.PromptTokens,
		CompletionTokens: result.CompletionTokens,
		CostMicroUSD:     result.ChargedMicroUSD,
		CostBasis:        string(result.ChargeBasis),
	})
	if err != nil {
		return fmt.Errorf("artifact storage failed: %w", err)
	}
	if _, _, err := store.Get(ctx, provider.KindScript, digest); err != nil {
		return fmt.Errorf("artifact read-back verification failed: %w", err)
	}

	evidence := map[string]any{
		"model":             model,
		"generation_id":     result.GenerationID,
		"request_id":        result.RequestID,
		"prompt_tokens":     result.PromptTokens,
		"completion_tokens": result.CompletionTokens,
		"text":              result.Text,
		"charged_tokens":    result.ChargedTokens,
		"charged_micro_usd": result.ChargedMicroUSD,
		"charge_basis":      result.ChargeBasis,
		"artifact_sha256":   digest,
		"artifact_verified": true,
		"ledger_records":    ledger.Records(),
	}
	// Free metadata lookup: the provider's own cost figure for reconciliation.
	if cost, cerr := p.Client().GenerationCost(ctx, key, result.GenerationID); cerr == nil {
		evidence["provider_total_cost_usd"] = cost.TotalCostUSD.String()
		evidence["provider_tokens_prompt"] = cost.PromptTokens
		evidence["provider_tokens_completion"] = cost.CompletionTokens
	} else {
		evidence["provider_cost_lookup"] = "unavailable: " + cerr.Error()
	}
	return json.NewEncoder(os.Stdout).Encode(evidence)
}
