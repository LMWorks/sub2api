//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The account's own model_mapping decides which model a CPR account is asked
// for; nothing else in the body changes, and usage still names what the client
// asked for beside what was sent.
func TestCPRAccountModelMappingIsSent(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	defer enc.Close()
	plain := []byte(`{ "model":"gpt-6.2-sol","reasoning":{"effort":"max"},"input":"hi" }`)
	for _, tc := range []struct {
		name, encoding string
		body           []byte
	}{{"plain", "", plain}, {"compressed", "zstd", enc.EncodeAll(plain, nil)}} {
		t.Run(tc.name, func(t *testing.T) {
			seen := &rawRelaySeen{}
			svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				seen.record(r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_cpr","model":"gpt-6.1-terra","usage":{"input_tokens":2,"output_tokens":1}}`)
			})
			account.Credentials["model_mapping"] = map[string]any{"gpt-6.2-sol": "gpt-6.1-terra", "gpt-6-luna": "gpt-6-luna"}
			c, _, body := rawRelayTestContext(t, context.Background(), "/v1/responses", tc.body, tc.encoding, nil)

			result, err := svc.Forward(context.Background(), c, account, body)

			require.NoError(t, err)
			require.Equal(t, `{ "model":"gpt-6.1-terra","reasoning":{"effort":"max"},"input":"hi" }`, string(seen.rawBody))
			require.Empty(t, seen.header.Get("Content-Encoding"))
			require.Equal(t, "gpt-6.2-sol", result.Model)
			require.Equal(t, "gpt-6.1-terra", result.UpstreamModel)
		})
	}
}

func TestCPRAccountModelMappingInWSFrames(t *testing.T) {
	account := newCPRTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"gpt-6.2-sol": "gpt-6.1-terra", "gpt-6-luna": "gpt-6-luna"}
	svc := &OpenAIGatewayService{}
	for _, tc := range []struct{ asked, sent string }{{"gpt-6.2-sol", "gpt-6.1-terra"}, {"gpt-6.1-terra", "gpt-6.1-terra"}} {
		c, _, _ := rawRelayTestContext(t, context.Background(), "/v1/responses", nil, "", nil)
		frame := []byte(`{ "type":"response.create","model":"` + tc.asked + `","input":[] }`)
		meta := &openAIWSPassthroughUsageMeta{}

		out, err := svc.patchOpenAIRawRelayWSFrame(context.Background(), c, nil, account, &OpenAIWSIngressHooks{}, meta, 1, frame)

		require.NoError(t, err)
		require.Equal(t, tc.sent, gjson.GetBytes(out, "model").String())
		if tc.asked == tc.sent {
			require.Equal(t, frame, out)
		}
		asked, sent := meta.turnModels("")
		require.Equal(t, tc.asked, asked)
		require.Equal(t, tc.sent, sent)
	}
}

func TestCPRSentModelLeavesOtherBodiesAlone(t *testing.T) {
	account := newCPRTestAccount()
	for _, body := range []string{``, `{"input":"hi"}`, `--b "model":"gpt-6.2-sol"`, `{"model":"gpt-6.2-sol"}`} {
		require.Equal(t, body, string(withCPRSentModel(account, []byte(body))))
	}
}
