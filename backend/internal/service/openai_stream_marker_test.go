//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type streamMarkerRepo struct {
	AccountRepository
	mu     sync.Mutex
	extra  map[string]any
	writes chan OpenAIStreamMarkerState
}

func newStreamMarkerRepo(extra map[string]any) *streamMarkerRepo {
	return &streamMarkerRepo{extra: extra, writes: make(chan OpenAIStreamMarkerState, 16)}
}

func (r *streamMarkerRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &Account{ID: id, Extra: r.extra}, nil
}

func (r *streamMarkerRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	if raw, ok := updates[OpenAIStreamMarkerExtraKey]; ok {
		r.writes <- raw.(OpenAIStreamMarkerState)
	}
	return nil
}

func (r *streamMarkerRepo) next(t *testing.T) OpenAIStreamMarkerState {
	t.Helper()
	select {
	case s := <-r.writes:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no stream marker write")
		return OpenAIStreamMarkerState{}
	}
}

func (r *streamMarkerRepo) none(t *testing.T) {
	t.Helper()
	select {
	case s := <-r.writes:
		t.Fatalf("unexpected write: %+v", s)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOpenAIPayloadHasStreamMarker(t *testing.T) {
	for payload, want := range map[string]bool{
		`{"type":"response.output_text.delta","safety_buffering":false,"delta":"391"}`:     true,
		`{"type":"response.created","safety_buffering":{"reasons":["x"]},"response":{}}`:   true,
		`{"type":"response.output_text.delta","delta":"391"}`:                              false,
		`{"type":"response.output_text.delta","delta":"\"safety_buffering\":false"}`:       false,
		`{"type":"response.completed","response":{"metadata":{"safety_buffering":false}}}`: false,
	} {
		require.Equal(t, want, openAIPayloadHasStreamMarker([]byte(payload)), payload)
	}
}

func TestOpenAIStreamMarkerCountsOnlyFinishedStreamsWithOutput(t *testing.T) {
	repo := newStreamMarkerRepo(nil)
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := newCPRTestAccount()
	oauth := *account
	oauth.Type = AccountTypeOAuth
	svc.noteOpenAIStreamMarker(account, "gpt-6.3-astra", "response.failed", 5, false)
	svc.noteOpenAIStreamMarker(account, "gpt-6.3-astra", "response.incomplete", 5, false)
	svc.noteOpenAIStreamMarker(account, "gpt-6.3-astra", "response.completed", 0, false)
	svc.noteOpenAIStreamMarker(account, " ", "response.completed", 5, false)
	svc.noteOpenAIStreamMarker(&oauth, "gpt-6.3-astra", "response.completed", 5, false)
	repo.none(t)
	svc.noteOpenAIStreamMarker(account, "gpt-6.3-astra", "response.completed", 5, false)
	require.Equal(t, 1, repo.next(t).Models["gpt-6.3-astra"].Missing)
}

// The run of misses survives a restart, and one stream with the key ends it.
func TestOpenAIStreamMarkerMergesStoredRunAndClearsIt(t *testing.T) {
	since := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	repo := newStreamMarkerRepo(map[string]any{OpenAIStreamMarkerExtraKey: map[string]any{"models": map[string]any{
		"gpt-6.3-astra": map[string]any{"missing": 40, "missing_since": since.Format(time.RFC3339), "seen_at": since.Add(-time.Minute).Format(time.RFC3339), "at": since.Format(time.RFC3339)},
		"gpt-6.2-sol":   map[string]any{"missing": 0, "seen_at": since.Format(time.RFC3339), "at": since.Format(time.RFC3339)},
	}}})
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := newCPRTestAccount()
	note := func(seen bool) {
		svc.noteOpenAIStreamMarker(account, "gpt-6.3-astra", "response.completed", 5, seen)
	}
	note(false)
	got := repo.next(t)
	astra := got.Models["gpt-6.3-astra"]
	require.Equal(t, 41, astra.Missing)
	require.True(t, astra.MissingSince.Equal(since))
	require.NotNil(t, astra.SeenAt)
	require.NotNil(t, got.Models["gpt-6.2-sol"].SeenAt, "models without new streams are kept")

	require.Eventually(t, func() bool {
		svc.streamMarkers.mu.Lock()
		defer svc.streamMarkers.mu.Unlock()
		return !svc.streamMarkers.accounts[account.ID].flushing
	}, time.Second, time.Millisecond)
	note(false)
	repo.none(t) // same answer within the interval: counted, not written
	note(true)
	astra = repo.next(t).Models["gpt-6.3-astra"]
	require.Zero(t, astra.Missing)
	require.Nil(t, astra.MissingSince)
}

func TestOpenAIStreamMarkerBoundsModels(t *testing.T) {
	var markers openAIStreamMarkers
	start := time.Now()
	for i := 0; i < openAIStreamMarkerMaxModels+5; i++ {
		markers.add(1, strings.Repeat("m", i+1), true, start.Add(time.Duration(i)*time.Second))
	}
	models := markers.accounts[1].models
	require.Len(t, models, openAIStreamMarkerMaxModels)
	require.NotContains(t, models, "m")
	require.Contains(t, models, strings.Repeat("m", openAIStreamMarkerMaxModels+5))
}

func TestCPRRelayStreamMarkerFromSSE(t *testing.T) {
	marked := strings.ReplaceAll(rawRelaySSE, `","response":`, `","safety_buffering":false,"response":`)
	require.NotEqual(t, rawRelaySSE, marked)
	for _, tc := range []struct {
		body    string
		missing int
	}{{rawRelaySSE, 1}, {marked, 0}} {
		svc, account := rawRelayTestSetup(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, tc.body)
		})
		repo := newStreamMarkerRepo(nil)
		svc.accountRepo = repo
		plain := []byte(`{"model":"gpt-6.3-astra","stream":true,"input":"hi"}`)
		c, rec, decoded := rawRelayTestContext(t, context.Background(), "/v1/responses", plain, "", nil)
		// A channel mapping only rewrites what Forward is given, not what CPR gets.
		_, err := svc.Forward(context.Background(), c, account, []byte(strings.Replace(string(decoded), "gpt-6.3-astra", "gpt-6-luna", 1)))
		require.NoError(t, err)
		require.Equal(t, tc.body, rec.Body.String())
		got := repo.next(t)
		require.Len(t, got.Models, 1)
		require.Equal(t, tc.missing, got.Models["gpt-6.3-astra"].Missing)
	}
}

func TestCPRRelayStreamMarkerPerWebSocketTurn(t *testing.T) {
	repo := newStreamMarkerRepo(nil)
	h := startRawRelayWSWithRepo(t, repo, rawRelayWSFirstFrame)
	rawRelayRecv(t, h.upstream.frames)
	up := rawRelayRecv(t, h.upstream.conns)
	for _, event := range []string{
		`{"type":"response.created","safety_buffering":false,"response":{"id":"resp_1","model":"gpt-5.5"}}`,
		`{"type":"response.completed","safety_buffering":false,"response":{"id":"resp_1","model":"gpt-5.5","usage":{"input_tokens":11,"output_tokens":7}}}`,
	} {
		h.send(t, up, event)
		h.clientReads(t)
	}
	require.Zero(t, repo.next(t).Models["gpt-5.5"].Missing)

	// The next turn answers for itself: the earlier key does not carry over.
	h.send(t, h.client, `{"type":"response.create","model":"gpt-5.5","previous_response_id":"resp_1","input":[]}`)
	rawRelayRecv(t, h.upstream.frames)
	h.send(t, up, `{"type":"response.completed","response":{"id":"resp_2","model":"gpt-5.5","usage":{"input_tokens":3,"output_tokens":2}}}`)
	h.clientReads(t)
	require.Equal(t, 1, repo.next(t).Models["gpt-5.5"].Missing)
	_ = h.client.CloseNow()
}
