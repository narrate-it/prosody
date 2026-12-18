package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fixtureKey is a local test value. Tests never read environment credentials
// and fixture servers never qualify the live provider.
const fixtureKey = "fixture-key-not-real"

func fixtureClient(t *testing.T, requests *atomic.Int64, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.base = srv.URL
	return c
}

func okRewriteBody(content string) string {
	return `{"id":"gen-fixture","choices":[{"message":{"content":` + jsonString(content) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func goodRewrite() RewriteRequest {
	return RewriteRequest{Model: "fixture/model", Instructions: "condense", Source: "source material", MaxTokens: 64}
}

func TestRewriteRefusesInvalidCredentialsBeforeTransport(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	for _, key := range []string{"", "with space", "line\nbreak", "carriage\rreturn", "non-ascii-é", strings.Repeat("k", 513)} {
		out, err := c.Rewrite(context.Background(), key, goodRewrite())
		if err == nil || out.Outcome.State != NotDispatched || out.Text != "" {
			t.Fatalf("key %q: expected not-dispatched refusal, got %+v / %v", key, out.Outcome, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid credentials made %d requests", requests.Load())
	}
}

func TestRewriteRefusesInvalidRequestsBeforeTransport(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	bad := []RewriteRequest{
		{Model: "", Instructions: "i", Source: "s", MaxTokens: 1},
		{Model: "m", Source: "", MaxTokens: 1},
		{Model: "m", Source: "   ", MaxTokens: 1},
		{Model: "m", Source: "s", MaxTokens: 0},
		{Model: "m", Source: "s", MaxTokens: MaxRewriteCompletionTokens + 1},
		{Model: "m", Source: string([]byte{0xff}), MaxTokens: 1},
		{Model: "m", Instructions: string([]byte{0xff}), Source: "s", MaxTokens: 1},
		{Model: "m", Source: strings.Repeat("x", MaxSourceBytes+1), MaxTokens: 1},
		{Model: "m", Instructions: strings.Repeat("x", MaxInstructionsBytes+1), Source: "s", MaxTokens: 1},
	}
	for i, r := range bad {
		out, err := c.Rewrite(context.Background(), fixtureKey, r)
		if err == nil || out.Outcome.State != NotDispatched {
			t.Fatalf("case %d: expected not-dispatched refusal, got %+v / %v", i, out.Outcome, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid requests made %d requests", requests.Load())
	}
}

func TestRewriteSuccessShapesOneBoundedRequest(t *testing.T) {
	var requests atomic.Int64
	var gotPath, gotAuth string
	var gotPayload struct {
		Model     string              `json:"model"`
		Messages  []map[string]string `json:"messages"`
		MaxTokens int                 `json:"max_tokens"`
		Stream    bool                `json:"stream"`
	}
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotPayload)
		w.Header().Set("X-Request-Id", "req-header")
		w.Header().Set("X-Generation-Id", "gen-header")
		_, _ = w.Write([]byte(okRewriteBody("A concise briefing.")))
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("expected exactly one request, got %d", requests.Load())
	}
	if gotPath != "/chat/completions" || gotAuth != "Bearer "+fixtureKey {
		t.Fatalf("wrong path/auth: %q", gotPath)
	}
	if gotPayload.Model != "fixture/model" || gotPayload.MaxTokens != 64 || gotPayload.Stream {
		t.Fatalf("wrong payload: %+v", gotPayload)
	}
	if len(gotPayload.Messages) != 2 || gotPayload.Messages[0]["role"] != "system" || gotPayload.Messages[1]["role"] != "user" ||
		gotPayload.Messages[1]["content"] != "source material" {
		t.Fatalf("wrong message shaping: %+v", gotPayload.Messages)
	}
	if out.Text != "A concise briefing." || out.Outcome.State != ResponseReceived {
		t.Fatalf("unexpected result: %+v", out)
	}
	if out.GenerationID != "gen-fixture" || out.RequestID != "req-header" {
		t.Fatalf("references wrong: %+v", out)
	}
	if out.PromptTokens != 11 || out.CompletionTokens != 7 {
		t.Fatalf("usage wrong: %+v", out)
	}
}

func TestRewriteRefusesUnusableOutputButKeepsReferences(t *testing.T) {
	cases := map[string]string{
		"empty content":    `{"id":"gen-1","choices":[{"message":{"content":"  "},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`,
		"truncated finish": `{"id":"gen-1","choices":[{"message":{"content":"text"},"finish_reason":"length"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`,
		"two choices":      `{"id":"gen-1","choices":[{"message":{"content":"a"},"finish_reason":"stop"},{"message":{"content":"b"},"finish_reason":"stop"}]}`,
		"no choices":       `{"id":"gen-1","choices":[]}`,
		"malformed json":   `{"id":`,
		"lone surrogate":   `{"id":"gen-1","choices":[{"message":{"content":"\ud800"},"finish_reason":"stop"}]}`,
		"missing content":  `{"id":"gen-1","choices":[{"finish_reason":"stop"}]}`,
	}
	for name, body := range cases {
		var requests atomic.Int64
		c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", "req-"+name)
			_, _ = w.Write([]byte(body))
		})
		out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
		if err == nil || out.Text != "" {
			t.Fatalf("%s: expected rejection without usable text, got %+v / %v", name, out, err)
		}
		if out.Outcome.State != ResponseReceived {
			t.Fatalf("%s: complete response should be response_received, got %s", name, out.Outcome.State)
		}
		if requests.Load() != 1 {
			t.Fatalf("%s: expected one request, got %d", name, requests.Load())
		}
	}
}

func TestRewriteRefusesRawInvalidUTF8Response(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Generation-Id", "gen-bad")
		_, _ = w.Write([]byte{'{', '"', 'i', 'd', '"', ':', '"', 0xff, '"', '}'})
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	if err == nil || out.Text != "" || out.GenerationID != "gen-bad" {
		t.Fatalf("expected rejection with header observation kept, got %+v / %v", out, err)
	}
}

func TestRewriteHTTPFailureIsMayHaveActed(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-500")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"provider detail must not be adopted"}`))
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Status != 500 || pe.RequestID != "req-500" {
		t.Fatalf("expected typed HTTP failure, got %v", err)
	}
	if out.Outcome.State != MayHaveActed || out.Text != "" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if strings.Contains(err.Error(), "provider detail") {
		t.Fatal("error renders provider body")
	}
	if requests.Load() != 1 {
		t.Fatalf("expected exactly one attempt, got %d", requests.Load())
	}
}

func TestRewriteRefusesOversizedResponse(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		chunk := strings.Repeat("x", 64<<10)
		for i := int64(0); i <= maxRewriteResponseBytes; i += int64(len(chunk)) {
			_, _ = w.Write([]byte(chunk))
		}
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	if err == nil || out.Outcome.State != MayHaveActed || out.Text != "" {
		t.Fatalf("expected bounded refusal, got %+v / %v", out, err)
	}
}

func TestRedirectIsRefusedAndCredentialStaysOnOrigin(t *testing.T) {
	var targetRequests atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests.Add(1)
	}))
	defer target.Close()
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/chat/completions", http.StatusTemporaryRedirect)
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	if err == nil || out.Outcome.State != MayHaveActed {
		t.Fatalf("expected redirect refusal, got %+v / %v", out, err)
	}
	if targetRequests.Load() != 0 {
		t.Fatal("credential followed redirect to another origin")
	}
}

func TestCancelledContextStopsBeforeTransport(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := c.Rewrite(ctx, fixtureKey, goodRewrite())
	if !errors.Is(err, context.Canceled) || out.Outcome.State != NotDispatched {
		t.Fatalf("expected not-dispatched cancellation, got %+v / %v", out, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("cancelled call made %d requests", requests.Load())
	}
}

func TestTransportFailureIsMayHaveActed(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("hijack unavailable")
			return
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	})
	out, err := c.Rewrite(context.Background(), fixtureKey, goodRewrite())
	if err == nil || out.Outcome.State != MayHaveActed || out.Text != "" {
		t.Fatalf("expected may-have-acted transport failure, got %+v / %v", out, err)
	}
}

func TestSynthesizeReturnsOriginalAudioBytes(t *testing.T) {
	var requests atomic.Int64
	audio := []byte{0x49, 0x44, 0x33, 0x04, 0x00, 0x01, 0x02}
	var gotPayload map[string]string
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotPayload)
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("X-Generation-Id", "gen-speech")
		_, _ = w.Write(audio)
	})
	out, err := c.Synthesize(context.Background(), fixtureKey, SpeechRequest{Model: "fixture/tts", Voice: "voice-1", Text: "hello"})
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	if string(out.Audio) != string(audio) || out.ContentType != "audio/mpeg" || out.GenerationID != "gen-speech" {
		t.Fatalf("unexpected speech result: %+v", out)
	}
	if gotPayload["response_format"] != "mp3" || gotPayload["input"] != "hello" || gotPayload["voice"] != "voice-1" {
		t.Fatalf("wrong speech shaping: %+v", gotPayload)
	}
	if requests.Load() != 1 {
		t.Fatalf("expected one request, got %d", requests.Load())
	}
}

func TestSynthesizeRefusesInvalidRequestsBeforeTransport(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	bad := []SpeechRequest{
		{Model: "", Voice: "v", Text: "t"},
		{Model: "m", Voice: "", Text: "t"},
		{Model: "m", Voice: "v", Text: "  "},
		{Model: "m", Voice: "v", Text: string([]byte{0xff})},
		{Model: "m", Voice: "v", Text: strings.Repeat("x", MaxSpeechTextBytes+1)},
	}
	for i, r := range bad {
		out, err := c.Synthesize(context.Background(), fixtureKey, r)
		if err == nil || out.Outcome.State != NotDispatched || out.Audio != nil {
			t.Fatalf("case %d: expected not-dispatched refusal, got %+v / %v", i, out, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid speech requests made %d requests", requests.Load())
	}
}

func TestSynthesizeRefusesNonAudioOrEmptyResponses(t *testing.T) {
	for name, tc := range map[string]struct {
		contentType string
		body        []byte
	}{
		"json error body": {"application/json", []byte(`{"error":"no audio"}`)},
		"empty audio":     {"audio/mpeg", nil},
	} {
		var requests atomic.Int64
		c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.contentType)
			_, _ = w.Write(tc.body)
		})
		out, err := c.Synthesize(context.Background(), fixtureKey, SpeechRequest{Model: "m", Voice: "v", Text: "t"})
		if err == nil || out.Audio != nil {
			t.Fatalf("%s: expected refusal without audio, got %+v / %v", name, out, err)
		}
	}
}

func TestGenerationCostReadsProviderFigure(t *testing.T) {
	var requests atomic.Int64
	var gotQuery string
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"data":{"total_cost":0.000031,"tokens_prompt":11,"tokens_completion":7}}`))
	})
	out, err := c.GenerationCost(context.Background(), fixtureKey, "gen-abc123")
	if err != nil {
		t.Fatalf("unexpected failure: %v", err)
	}
	if out.TotalCostUSD.String() != "0.000031" || out.PromptTokens != 11 || out.CompletionTokens != 7 {
		t.Fatalf("unexpected cost observation: %+v", out)
	}
	if gotQuery != "id=gen-abc123" || requests.Load() != 1 {
		t.Fatalf("unexpected query %q with %d requests", gotQuery, requests.Load())
	}
}

func TestGenerationCostRefusesInvalidReferencesBeforeTransport(t *testing.T) {
	var requests atomic.Int64
	c := fixtureClient(t, &requests, func(w http.ResponseWriter, r *http.Request) {})
	for _, id := range []string{"", "a/b", "a?b", "a#b", "a&b", "a b", "a\nb", strings.Repeat("g", 201)} {
		if _, err := c.GenerationCost(context.Background(), fixtureKey, id); err == nil {
			t.Fatalf("expected refusal for %q", id)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid references made %d requests", requests.Load())
	}
}
