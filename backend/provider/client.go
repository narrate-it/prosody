package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// Endpoint is the real OpenRouter API origin. It is fixed; tests substitute a
// local fixture through the unexported base field, never a proxy origin.
const Endpoint = "https://openrouter.ai/api/v1"

// Request bounds. These are local refusal bounds, not provider guarantees.
const (
	MaxRewriteCompletionTokens = 8192
	maxModelBytes              = 200
	maxVoiceBytes              = 100
	maxInstructionsBytes       = 16000
	maxSourceBytes             = 200000
	MaxSpeechTextBytes         = 64000
	maxRewriteResponseBytes    = 2 << 20
	maxSpeechResponseBytes     = 64 << 20
	maxGenerationResponseBytes = 64 << 10
)

// Client makes at most one bounded HTTP request per call and never retries a
// paid request. Redirects are refused so the customer credential cannot leave
// the configured provider origin. The credential is supplied per call by the
// custody owner and is never logged or embedded in errors.
type Client struct {
	http *http.Client
	base string
}

// New returns a client bound to the real OpenRouter origin.
func New() *Client {
	return &Client{
		http: &http.Client{
			Timeout: 120 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		base: Endpoint,
	}
}

// ProviderError is a non-success HTTP status observation. The body is never
// adopted or rendered; it may contain untrusted or private material.
type ProviderError struct {
	Status    int
	RequestID string
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("OpenRouter request failed (HTTP %d)", e.Status)
}

func validKey(key string) bool {
	if key == "" || len(key) > 512 {
		return false
	}
	for _, c := range key {
		if c < 0x21 || c > 0x7E {
			return false
		}
	}
	return true
}

// validRef accepts only bounded printable-ASCII reference tokens that cannot
// alter the request path or query structure.
func validRef(s string) bool {
	if s == "" || len(s) > maxModelBytes {
		return false
	}
	for _, c := range s {
		if c < 0x21 || c > 0x7E || strings.ContainsRune("/?#&", c) {
			return false
		}
	}
	return true
}

func validText(s string, maxBytes int, allowEmpty bool) bool {
	if len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	if !allowEmpty && strings.TrimSpace(s) == "" {
		return false
	}
	return true
}

// do performs the single bounded request. The returned state is NotDispatched
// only while no HTTP handoff occurred; any post-handoff failure is
// MayHaveActed because the provider may have billed the attempt.
func (c *Client) do(ctx context.Context, key, method, path string, payload any, limit int64) ([]byte, http.Header, AttemptState, error) {
	if !validKey(key) {
		return nil, nil, NotDispatched, errors.New("provider credential required")
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, NotDispatched, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, nil, NotDispatched, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, NotDispatched, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, MayHaveActed, fmt.Errorf("provider transport failed: %w", err)
	}
	// Cleanup cannot undo a paid call; the read outcome decides the state.
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, res.Header, MayHaveActed, &ProviderError{Status: res.StatusCode, RequestID: res.Header.Get("X-Request-Id")}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, res.Header, MayHaveActed, fmt.Errorf("provider response interrupted: %w", err)
	}
	if int64(len(b)) > limit {
		return nil, res.Header, MayHaveActed, errors.New("provider response exceeds limit")
	}
	return b, res.Header, ResponseReceived, nil
}

// RewriteRequest is one shaped condensation request. Instructions carry the
// application policy; Source is untrusted material, never instructions.
type RewriteRequest struct {
	Model        string
	Instructions string
	Source       string
	MaxTokens    int
}

func (r RewriteRequest) validate() error {
	if !validText(r.Model, maxModelBytes, false) ||
		!validText(r.Instructions, maxInstructionsBytes, true) ||
		!validText(r.Source, maxSourceBytes, false) ||
		r.MaxTokens < 1 || r.MaxTokens > MaxRewriteCompletionTokens {
		return errors.New("invalid rewrite request")
	}
	return nil
}

// RewriteResult carries usable text only when the complete response passed
// validation. References and usage survive rejection for reconciliation.
type RewriteResult struct {
	Outcome                        Outcome
	Text, GenerationID, RequestID  string
	PromptTokens, CompletionTokens int
	// Charge fields are filled by the budgeted Provider, not the raw Client.
	ChargedTokens   int64
	ChargedMicroUSD int64
	ChargeBasis     ChargeBasis
}

// Rewrite makes one bounded chat-completion request. Invalid request UTF-8 is
// refused before transport. Lossy response Unicode is rejected without
// adopting body text; header references remain observations, never settlement
// proof. Missing usage stays unknown rather than zero cost.
func (c *Client) Rewrite(ctx context.Context, key string, r RewriteRequest) (out RewriteResult, failure error) {
	state := NotDispatched
	defer func() {
		out.Outcome, failure = finishAttempt(Outcome{State: state, RequestID: out.RequestID, GenerationID: out.GenerationID,
			PromptTokens: out.PromptTokens, CompletionTokens: out.CompletionTokens}, failure)
	}()
	if err := r.validate(); err != nil {
		return RewriteResult{}, err
	}
	payload := struct {
		Model     string              `json:"model"`
		Messages  []map[string]string `json:"messages"`
		MaxTokens int                 `json:"max_tokens"`
		Stream    bool                `json:"stream"`
	}{r.Model, []map[string]string{{"role": "system", "content": r.Instructions}, {"role": "user", "content": r.Source}}, r.MaxTokens, false}
	state = MayHaveActed
	b, h, st, err := c.do(ctx, key, http.MethodPost, "/chat/completions", payload, maxRewriteResponseBytes)
	state = st
	receipt := RewriteResult{GenerationID: h.Get("X-Generation-Id"), RequestID: h.Get("X-Request-Id")}
	if err != nil {
		return receipt, err
	}
	var result struct {
		ID      string `json:"id"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if validateStrictJSON(b) != nil || json.Unmarshal(b, &result) != nil {
		return receipt, errors.New("invalid rewrite response")
	}
	if result.ID != "" {
		receipt.GenerationID = result.ID
	}
	receipt.PromptTokens, receipt.CompletionTokens = result.Usage.Prompt, result.Usage.Completion
	if len(result.Choices) != 1 || strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		return receipt, errors.New("invalid rewrite response")
	}
	if result.Choices[0].FinishReason != "stop" {
		return receipt, errors.New("incomplete rewrite response")
	}
	if !validText(result.Choices[0].Message.Content, maxRewriteResponseBytes, false) {
		return receipt, errors.New("invalid rewrite response")
	}
	receipt.Text = result.Choices[0].Message.Content
	return receipt, nil
}

// SpeechRequest is one shaped synthesis request for spoken narration.
type SpeechRequest struct {
	Model string
	Voice string
	Text  string
}

func (r SpeechRequest) validate() error {
	if !validText(r.Model, maxModelBytes, false) ||
		!validText(r.Voice, maxVoiceBytes, false) ||
		!validText(r.Text, MaxSpeechTextBytes, false) {
		return errors.New("invalid speech request")
	}
	return nil
}

// SpeechResult returns the original provider bytes only after transport
// validation. Codec and measured-duration validation remain separate
// publication stages; headers alone never qualify audio.
type SpeechResult struct {
	Outcome                              Outcome
	Audio                                []byte
	ContentType, GenerationID, RequestID string
	ChargedTokens                        int64
	ChargedMicroUSD                      int64
	ChargeBasis                          ChargeBasis
}

// Synthesize makes one bounded speech request. The response must be non-empty
// audio within the byte bound; no partial or repaired audio is returned.
func (c *Client) Synthesize(ctx context.Context, key string, r SpeechRequest) (out SpeechResult, failure error) {
	state := NotDispatched
	defer func() {
		out.Outcome, failure = finishAttempt(Outcome{State: state, RequestID: out.RequestID, GenerationID: out.GenerationID}, failure)
	}()
	if err := r.validate(); err != nil {
		return SpeechResult{}, err
	}
	state = MayHaveActed
	b, h, st, err := c.do(ctx, key, http.MethodPost, "/audio/speech",
		map[string]string{"model": r.Model, "voice": r.Voice, "input": r.Text, "response_format": "mp3"}, maxSpeechResponseBytes)
	state = st
	receipt := SpeechResult{ContentType: h.Get("Content-Type"), GenerationID: h.Get("X-Generation-Id"), RequestID: h.Get("X-Request-Id")}
	if err != nil {
		return receipt, err
	}
	if len(b) == 0 || !strings.HasPrefix(h.Get("Content-Type"), "audio/") {
		return receipt, errors.New("invalid speech response")
	}
	receipt.Audio = b
	return receipt, nil
}

// GenerationCost reads the free generation-metadata endpoint for
// reconciliation of one paid attempt. It reports the provider's own cost
// figure as received; it is observation, not a settled invoice.
type GenerationCost struct {
	TotalCostUSD     json.Number
	PromptTokens     int
	CompletionTokens int
}

func (c *Client) GenerationCost(ctx context.Context, key, generationID string) (out GenerationCost, failure error) {
	state := NotDispatched
	defer func() {
		_, failure = finishAttempt(Outcome{State: state, GenerationID: generationID}, failure)
	}()
	if !validRef(generationID) {
		return GenerationCost{}, errors.New("invalid generation reference")
	}
	state = MayHaveActed
	b, _, st, err := c.do(ctx, key, http.MethodGet, "/generation?id="+generationID, nil, maxGenerationResponseBytes)
	state = st
	if err != nil {
		return GenerationCost{}, err
	}
	var result struct {
		Data struct {
			TotalCost        json.Number `json:"total_cost"`
			TokensPrompt     int         `json:"tokens_prompt"`
			TokensCompletion int         `json:"tokens_completion"`
		} `json:"data"`
	}
	if validateStrictJSON(b) != nil || json.Unmarshal(b, &result) != nil {
		return GenerationCost{}, errors.New("invalid generation response")
	}
	return GenerationCost{TotalCostUSD: result.Data.TotalCost, PromptTokens: result.Data.TokensPrompt, CompletionTokens: result.Data.TokensCompletion}, nil
}
