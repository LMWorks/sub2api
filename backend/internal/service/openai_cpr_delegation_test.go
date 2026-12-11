//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCPRDelegationIgnoresSub2RequestPolicies(t *testing.T) {
	seen := &rawRelaySeen{}
	svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		seen.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_cpr","model":"gpt-5.5","service_tier":"default","usage":{"input_tokens":2,"output_tokens":1}}`)
	})
	body := []byte(`{ "model":"gpt-5.5","reasoning":{"effort":"xhigh"},"service_tier":"priority","input":"hi" }`)
	ctx := WithOpenAIForwardModel(context.Background(), "mapped-by-sub2", false)
	c, _, _ := rawRelayTestContext(t, ctx, "/v1/responses", body, "", &Group{
		MaxReasoningEffort: "low", MaxReasoningEffortOverLimit: "downgrade",
	})

	result, err := svc.Forward(ctx, c, account, body)

	require.NoError(t, err)
	require.Equal(t, body, seen.rawBody, "CPR owns model, effort and tier transformations")
	require.NotNil(t, result)
	require.Equal(t, "gpt-5.5", result.Model)
}

func TestCPRDelegationEndpointsKeepWireBodyAndQuery(t *testing.T) {
	for _, endpoint := range []string{"/v1/responses", "/v1/responses/compact", "/backend-api/codex/responses/input_tokens", "/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/images/generations", "/v1/alpha/search"} {
		t.Run(endpoint, func(t *testing.T) {
			seen := &rawRelaySeen{}
			seenQuery := ""
			svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				seen.record(r)
				seenQuery = r.URL.RawQuery
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_cpr","data":[{"b64_json":"abc"}],"usage":{"input_tokens":2,"output_tokens":1}}`)
			})
			plain := []byte(`{ "model":"gpt-image-1","prompt":"cat","input":"hi", "messages":[] }`)
			enc, err := zstd.NewWriter(nil)
			require.NoError(t, err)
			wire := enc.EncodeAll(plain, nil)
			enc.Close()
			c, rec, body := rawRelayTestContext(t, context.Background(), endpoint+"?a=1&a=2", wire, "zstd", &Group{MaxReasoningEffort: "low"})
			var result *OpenAIForwardResult
			switch endpoint {
			case "/v1/chat/completions":
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "mapped")
			case "/v1/messages":
				result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "mapped")
			case "/v1/messages/count_tokens":
				err = svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, "mapped")
			case "/backend-api/codex/responses/input_tokens":
				err = svc.ForwardResponsesInputTokens(context.Background(), c, account, body)
			case "/v1/images/generations":
				parsed, parseErr := svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, parseErr)
				result, err = svc.ForwardImages(context.Background(), c, account, body, parsed, "mapped")
				require.NotNil(t, result)
				require.Equal(t, 1, result.ImageCount)
			case "/v1/alpha/search":
				result, err = svc.ForwardAlphaSearch(context.Background(), c, account, body)
			default:
				result, err = svc.Forward(context.Background(), c, account, body)
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, wire, seen.rawBody)
			require.Equal(t, "zstd", seen.header.Get("Content-Encoding"))
			require.Equal(t, "a=1&a=2", seenQuery)
			want := endpoint
			if endpoint == "/backend-api/codex/responses/input_tokens" {
				want = "/v1/responses/input_tokens"
			}
			require.Equal(t, want, seen.path)
		})
	}
}

func TestCPRDelegationMultipartEditsStayMultipart(t *testing.T) {
	var wire bytes.Buffer
	writer := multipart.NewWriter(&wire)
	require.NoError(t, writer.WriteField("model", "gpt-image-1"))
	require.NoError(t, writer.WriteField("prompt", "draw"))
	part, err := writer.CreateFormFile("image", "a.png")
	require.NoError(t, err)
	_, err = part.Write([]byte("fake-image-bytes"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	seen := &rawRelaySeen{}
	svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		seen.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"abc"}]}`)
	})
	c, _, body := rawRelayTestContext(t, context.Background(), "/v1/images/edits", wire.Bytes(), "", nil)
	c.Request.Header.Set("Content-Type", writer.FormDataContentType())
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "mapped")
	require.NoError(t, err)
	require.Equal(t, wire.Bytes(), seen.rawBody)
	require.Equal(t, writer.FormDataContentType(), seen.header.Get("Content-Type"))
	require.Equal(t, "gpt-image-1", result.Model)
	require.Equal(t, 1, result.ImageCount)
}

func TestCPRDelegationConnectionRefusedFailsOver(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	account := newCPRTestAccount()
	account.Credentials["base_url"] = server.URL
	svc := &OpenAIGatewayService{cfg: cprTestConfig(), httpUpstream: rawRelayTransport{}}
	c, rec, body := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(`{"model":"gpt-5.5"}`), "", nil)
	_, err := svc.Forward(context.Background(), c, account, body)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusBadGateway, failover.StatusCode)
	require.False(t, c.Writer.Written())
	require.Zero(t, rec.Body.Len())
}

func TestCPRDelegationConnectionRefusedContinuationStays(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	account := newCPRTestAccount()
	account.Credentials["base_url"] = server.URL
	svc := &OpenAIGatewayService{cfg: cprTestConfig(), httpUpstream: rawRelayTransport{}}
	c, rec, body := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(`{"model":"gpt-5.5","previous_response_id":"resp_1"}`), "", nil)
	_, err := svc.Forward(context.Background(), c, account, body)
	require.ErrorIs(t, err, ErrOpenAIRawRelayNotAccountFault)
	require.Equal(t, http.StatusBadGateway, rec.Code)
}

func TestCPRDelegationTargetCannotReachAdmin(t *testing.T) {
	for _, path := range []string{"/api/admin/accounts", "/v1/admin/accounts", "/v1/responses/../admin/accounts"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		_, err := cprRelayTargetURL(cprTestGatewayBase, c)
		require.Error(t, err, path)
	}
}

func TestCPRDelegationModelManifestAndBillingUseUpstream(t *testing.T) {
	account := newCPRTestAccount()
	body := []byte(`{"models":[{"slug":"gpt-6-sol","use_responses_lite":true}]}`)
	got, err := adjustAPIKeyCodexModelsManifest(body, account)
	require.NoError(t, err)
	require.Equal(t, body, got)
	for _, tc := range []struct{ observed, bill string }{{"default", "default"}, {"priority", "priority"}, {"", ""}, {"unknown", ""}} {
		requested := "priority"
		result := &OpenAIForwardResult{ServiceTier: &requested, UpstreamResponseServiceTier: tc.observed}
		ApplyOpenAIServiceTierBillingResolution(account, result)
		require.Equal(t, tc.bill, *result.ServiceTier)
	}
}

func TestCPRDelegationFailsOverOnAccountErrors(t *testing.T) {
	overloaded := `{"error":{"message":"Our servers are currently overloaded. Please try again later.","type":"server_error","code":"server_is_overloaded"}}`
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusUnauthorized, `{"error":{"code":"invalid_api_key","message":"bad key"}}`},
		{http.StatusTooManyRequests, `{"error":{"code":"rate_limit_exceeded","message":"Rate limit exceeded"}}`},
		{http.StatusInternalServerError, overloaded},
		{http.StatusBadGateway, overloaded},
		{http.StatusServiceUnavailable, overloaded},
		{http.StatusServiceUnavailable, `{"error":{"code":"no_available_provider","message":"no provider"}}`},
		{http.StatusGatewayTimeout, `upstream timed out`},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.body), func(t *testing.T) {
			svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
				c, rec, request := rawRelayTestContext(t, context.Background(), path, []byte(`{"model":"gpt-5.5"}`), "", nil)

				_, err := svc.Forward(context.Background(), c, account, request)

				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover, path)
				require.True(t, failover.RawRelayResponse)
				require.Equal(t, tc.status, failover.StatusCode)
				require.Equal(t, tc.body, string(failover.ResponseBody))
				require.Equal(t, "7", failover.ResponseHeaders.Get("Retry-After"))
				require.False(t, c.Writer.Written(), path)
				require.Zero(t, rec.Body.Len(), path)
			}
		})
	}
}

func TestCPRDelegationKeepsRequestFaultsAndContinuations(t *testing.T) {
	overloaded := `{"error":{"message":"Our servers are currently overloaded. Please try again later.","type":"server_error"}}`
	for _, tc := range []struct {
		name, request, body string
		status              int
	}{
		{"bad request", `{"model":"gpt-5.5"}`, `{"error":{"type":"invalid_request_error","message":"Unsupported parameter"}}`, http.StatusBadRequest},
		{"context window", `{"model":"gpt-5.5"}`, `{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}`, http.StatusBadRequest},
		{"continuation", `{"model":"gpt-5.5","previous_response_id":"resp_1"}`, overloaded, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			c, rec, request := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(tc.request), "", nil)

			_, err := svc.Forward(context.Background(), c, account, request)

			require.ErrorIs(t, err, ErrOpenAIRawRelayNotAccountFault)
			var failover *UpstreamFailoverError
			require.False(t, errors.As(err, &failover))
			require.Equal(t, tc.status, rec.Code)
			require.Equal(t, tc.body, rec.Body.String())
		})
	}
}

func TestCPRDelegationStreamFailsOverBeforeOutput(t *testing.T) {
	for name, frames := range map[string]string{
		"error event": "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_x\"}}\n\n" +
			"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_is_overloaded\",\"message\":\"Our servers are currently overloaded. Please try again later.\"}}\n\n",
		"response.failed": "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_x\"}}\n\n" +
			"data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_x\",\"status\":\"failed\",\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"Our servers are currently overloaded. Please try again later.\"}}}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Upstream-Only", "1")
				_, _ = io.WriteString(w, frames)
			})
			c, rec, request := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(`{"model":"gpt-5.5","stream":true}`), "", nil)

			_, err := svc.Forward(context.Background(), c, account, request)

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.True(t, failover.RawRelayResponse)
			require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
			require.Equal(t, "server_is_overloaded", gjson.GetBytes(failover.ResponseBody, "error.code").String())
			require.False(t, c.Writer.Written())
			require.Zero(t, rec.Body.Len())
			require.Empty(t, c.Writer.Header().Get("X-Upstream-Only"))
		})
	}
}

func TestCPRDelegationStreamRelaysHeldFramesOnOutput(t *testing.T) {
	frames := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_x\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"Our servers are currently overloaded.\"}}\n\n"
	svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, frames)
	})
	c, rec, request := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(`{"model":"gpt-5.5","stream":true}`), "", nil)

	_, err := svc.Forward(context.Background(), c, account, request)

	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, frames, rec.Body.String())
}

func TestCPRDelegationStreamNonRetryableErrorIsRelayed(t *testing.T) {
	frames := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_x\"}}\n\n" +
		"data: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"Invalid value for input\"}}\n\n"
	svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, frames)
	})
	c, rec, request := rawRelayTestContext(t, context.Background(), "/v1/responses", []byte(`{"model":"gpt-5.5","stream":true}`), "", nil)

	_, err := svc.Forward(context.Background(), c, account, request)

	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover))
	require.Equal(t, frames, rec.Body.String())
}
