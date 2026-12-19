//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardClaude55ThinkingRequest(t *testing.T, model, clientBody string) (*httptest.ResponseRecorder, *anthropicHTTPUpstreamRecorder, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(clientBody)), PlatformAnthropic)
	require.NoError(t, err)
	upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"` + model + `","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)),
	}}
	_, err = newForwardPartialUsageServiceForTest(upstream).Forward(context.Background(), c, newAnthropicOAuthAccountForPartialUsageTest(), parsed)
	return rec, upstream, err
}

// fork: a native /v1/messages request that names a Claude 5.5 model with a
// pre-5.5 thinking mode reaches the upstream in the nearest accepted mode
// instead of failing local validation with 400.
func TestDirectClaude55RequestAdaptsPre55ThinkingMode(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		thinking string
		wantType string
	}{
		{"sonnet enabled", "claude-sonnet-5-5", `{"type":"enabled","budget_tokens":4096}`, "adaptive"},
		{"sonnet disabled", "claude-sonnet-5-5", `{"type":"disabled"}`, "between_tools"},
		{"sonnet disabled with budget", "claude-sonnet-5-5", `{"type":"disabled","budget_tokens":0}`, "between_tools"},
		{"haiku enabled", "claude-haiku-5-5", `{"type":"enabled","budget_tokens":2048}`, "adaptive"},
		{"fable enabled", "claude-fable-5-2", `{"type":"enabled","budget_tokens":2048}`, "adaptive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, upstream, err := forwardClaude55ThinkingRequest(t, tc.model,
				`{"model":"`+tc.model+`","max_tokens":64,"stream":false,"thinking":`+tc.thinking+`,"messages":[{"role":"user","content":"hi"}]}`)

			require.NoError(t, err)
			require.NotEqual(t, http.StatusBadRequest, rec.Code)
			require.NotNil(t, upstream.lastReq, "request must reach the upstream")
			require.Equal(t, tc.wantType, gjson.GetBytes(upstream.lastBody, "thinking.type").String())
			require.False(t, gjson.GetBytes(upstream.lastBody, "thinking.budget_tokens").Exists())
		})
	}
}

// Opus 5.5 has no mode equivalent to disabled: dropping the field would make
// the model think (and bill) against the client's explicit request, so it is
// still rejected.
func TestDirectOpus55RequestWithDisabledThinkingIsStillRejected(t *testing.T) {
	rec, upstream, err := forwardClaude55ThinkingRequest(t, "claude-opus-5-5",
		`{"model":"claude-opus-5-5","max_tokens":64,"stream":false,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`)

	require.ErrorContains(t, err, "claude-opus-5-5 requires adaptive thinking")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Nil(t, upstream.lastReq)
}

// Requests the upstream accepts as sent are never rewritten.
func TestClaude55ThinkingNeedsAdapt(t *testing.T) {
	for _, tc := range []struct {
		model, body string
		want        bool
	}{
		{"claude-opus-5-5", `{"thinking":{"type":"enabled","budget_tokens":1}}`, true},
		{"claude-sonnet-5-5", `{"thinking":{"type":"disabled"}}`, true},
		{"claude-opus-5-5", `{"thinking":{"type":"disabled"}}`, false},
		{"claude-opus-5-5", `{"thinking":{"type":"adaptive"}}`, false},
		{"claude-sonnet-5-5", `{"thinking":{"type":"between_tools"}}`, false},
		{"claude-opus-5-5", `{"messages":[]}`, false},
		{"claude-sonnet-4-5", `{"thinking":{"type":"enabled","budget_tokens":1}}`, false},
		{"claude-haiku-5-5", `{"thinking":{"type":"disabled"}}`, false},
	} {
		require.Equal(t, tc.want, claude55ThinkingNeedsAdapt([]byte(tc.body), tc.model), "%s %s", tc.model, tc.body)
		if !tc.want {
			require.Equal(t, tc.body, string(adaptThinkingToClaude55([]byte(tc.body), tc.model)))
		}
	}
}

// The Chat Completions entry builds the upstream thinking mode from reasoning
// effort and never forwards the client's thinking field, so a pre-5.5 mode in
// the OpenAI-format body does not fail the request.
func TestForwardAsChatCompletions_Claude55IgnoresPre55ThinkingField(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"hi"}],"stream":true,"thinking":{"type":"enabled","budget_tokens":4096}}`)
	upstream := chatMetaStreamUpstream()
	svc := &GatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}

	_, err := svc.ForwardAsChatCompletions(context.Background(), chatMetaContext(body), account, body, nil)

	require.NoError(t, err)
	require.NotEmpty(t, upstream.lastBody)
	require.Equal(t, "adaptive", gjson.GetBytes(upstream.lastBody, "thinking.type").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "thinking.budget_tokens").Exists())
}

// An API-key account that maps claude-opus-5-5 to claude-sonnet-5-5 is judged
// against the mapped model: the Opus client's pre-5.5 mode is adapted for
// Sonnet 5.5 rather than rejected with Sonnet's 400.
func TestAccountMappingOpus55ToSonnet55AdaptsThinking(t *testing.T) {
	for name, tc := range map[string]struct{ thinking, wantType string }{
		"enabled":  {`{"type":"enabled","budget_tokens":4096}`, "adaptive"},
		"disabled": {`{"type":"disabled"}`, "between_tools"},
	} {
		t.Run(name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(
				`{"model":"claude-opus-5-5","max_tokens":64,"stream":false,"thinking":`+tc.thinking+`,"messages":[{"role":"user","content":"hi"}]}`)), PlatformAnthropic)
			require.NoError(t, err)
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)),
			}}
			account := &Account{
				ID: 502, Name: "anthropic-apikey-mapped", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Concurrency: 1, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{
					"api_key":       "sk-test",
					"model_mapping": map[string]any{"claude-opus-5-5": "claude-sonnet-5-5"},
				},
			}
			require.Equal(t, "claude-sonnet-5-5", account.GetMappedModel("claude-opus-5-5"))

			_, err = newForwardPartialUsageServiceForTest(upstream).Forward(context.Background(), c, account, parsed)

			require.NoError(t, err)
			require.NotEqual(t, http.StatusBadRequest, rec.Code)
			require.NotNil(t, upstream.lastReq, "request must reach the upstream")
			require.Equal(t, "claude-sonnet-5-5", gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, tc.wantType, gjson.GetBytes(upstream.lastBody, "thinking.type").String())
			require.False(t, gjson.GetBytes(upstream.lastBody, "thinking.budget_tokens").Exists())
		})
	}
}
