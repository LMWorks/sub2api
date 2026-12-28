package service

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

// Responses stream events carry a top-level safety_buffering key (false in
// ordinary traffic). On an account OpenAI has moved to a weaker model the whole
// stream comes without the key, while the model name in the response stays the
// one asked for. So it is the key's presence that is recorded, never its value.
//
// Some models (the luna ones) never carry it, on any account. The gateway only
// keeps the evidence per account and model; whether an account is degraded is
// for the reader of extra (the account manager), which can compare accounts.
const (
	OpenAIStreamMarkerExtraKey = "openai_stream_marker"

	openAIStreamMarkerFlushInterval = time.Minute
	openAIStreamMarkerFlushTimeout  = 5 * time.Second
	openAIStreamMarkerMaxModels     = 24
)

// OpenAIStreamMarkerModel is what the completed streams of one model on one
// account showed.
type OpenAIStreamMarkerModel struct {
	// Missing counts the completed streams without the key since the last one
	// that had it; MissingSince is the first of them.
	Missing      int        `json:"missing"`
	MissingSince *time.Time `json:"missing_since,omitempty"`
	// SeenAt is the last completed stream that had the key.
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// At is the last completed stream counted.
	At time.Time `json:"at"`
}

// OpenAIStreamMarkerState is the value under OpenAIStreamMarkerExtraKey.
type OpenAIStreamMarkerState struct {
	Models map[string]OpenAIStreamMarkerModel `json:"models"`
}

// openAIPayloadHasStreamMarker reports the key at the top level of an event.
// Nearly every healthy event has it, so callers stop asking after the first hit.
func openAIPayloadHasStreamMarker(payload []byte) bool {
	return bytes.Contains(payload, []byte("safety_buffering")) && gjson.GetBytes(payload, "safety_buffering").Exists()
}

type openAIStreamMarkerAccount struct {
	models    map[string]OpenAIStreamMarkerModel
	loaded    bool // merged with what extra held before this process started
	flushing  bool
	urgent    bool // a change worth writing at once arrived while flushing
	flushedAt time.Time
}

type openAIStreamMarkers struct {
	mu       sync.Mutex
	accounts map[int64]*openAIStreamMarkerAccount
}

// add counts one completed stream and reports whether the caller must flush.
func (t *openAIStreamMarkers) add(accountID int64, model string, seen bool, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.accounts == nil {
		t.accounts = map[int64]*openAIStreamMarkerAccount{}
	}
	acc := t.accounts[accountID]
	if acc == nil {
		acc = &openAIStreamMarkerAccount{models: map[string]OpenAIStreamMarkerModel{}}
		t.accounts[accountID] = acc
	}
	m, known := acc.models[model]
	flipped := !known || seen != (m.Missing == 0)
	m.At = now
	if seen {
		m.Missing, m.MissingSince, m.SeenAt = 0, nil, &now
	} else {
		if m.Missing == 0 {
			m.MissingSince = &now
		}
		m.Missing++
	}
	acc.models[model] = m
	acc.trim()
	if acc.flushing {
		acc.urgent = acc.urgent || flipped
		return false
	}
	if !flipped && now.Sub(acc.flushedAt) < openAIStreamMarkerFlushInterval {
		return false
	}
	acc.flushing = true
	return true
}

// trim drops the longest unused models: the names come from clients.
func (a *openAIStreamMarkerAccount) trim() {
	for len(a.models) > openAIStreamMarkerMaxModels {
		oldest := ""
		for name, m := range a.models {
			if oldest == "" || m.At.Before(a.models[oldest].At) {
				oldest = name
			}
		}
		delete(a.models, oldest)
	}
}

// merge adds what extra held to the streams counted since the process started.
func (a *openAIStreamMarkerAccount) merge(stored OpenAIStreamMarkerState) {
	for name, old := range stored.Models {
		m, ok := a.models[name]
		switch {
		case !ok:
			m = old
		case m.SeenAt != nil:
			// Seen again since the start: the older run of misses is over.
		default:
			m.SeenAt = old.SeenAt
			if old.Missing > 0 {
				m.Missing += old.Missing
				m.MissingSince = old.MissingSince
			}
		}
		a.models[name] = m
	}
	a.trim()
	a.loaded = true
}

func openAIStreamMarkerStateFromExtra(extra map[string]any) OpenAIStreamMarkerState {
	var state OpenAIStreamMarkerState
	raw, ok := extra[OpenAIStreamMarkerExtraKey]
	if !ok {
		return state
	}
	if data, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(data, &state)
	}
	return state
}

// noteOpenAIStreamMarker counts a finished Responses stream of a CPR account.
// Only a completed one that produced output says anything: a failed or
// cancelled one, or a warm-up without output, may end before the key shows.
// model must be the one sent upstream, not one a channel mapping bills.
func (s *OpenAIGatewayService) noteOpenAIStreamMarker(account *Account, model, terminalEvent string, outputTokens int, seen bool) {
	model = strings.TrimSpace(model)
	if s == nil || s.accountRepo == nil || !account.IsCPR() || model == "" || len(model) > 128 ||
		terminalEvent != "response.completed" || outputTokens <= 0 {
		return
	}
	if s.streamMarkers.add(account.ID, model, seen, time.Now()) {
		go s.flushOpenAIStreamMarkers(account.ID)
	}
}

func (s *OpenAIGatewayService) flushOpenAIStreamMarkers(accountID int64) {
	t := &s.streamMarkers
	for {
		err := s.writeOpenAIStreamMarkers(accountID)
		if err != nil {
			slog.Debug("openai stream marker: not saved", "account_id", accountID, "error", err)
		}
		t.mu.Lock()
		acc := t.accounts[accountID]
		again := acc.urgent && err == nil
		acc.urgent = false
		acc.flushing = again
		acc.flushedAt = time.Now()
		t.mu.Unlock()
		if !again {
			return
		}
	}
}

func (s *OpenAIGatewayService) writeOpenAIStreamMarkers(accountID int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), openAIStreamMarkerFlushTimeout)
	defer cancel()
	t := &s.streamMarkers
	t.mu.Lock()
	acc := t.accounts[accountID]
	loaded := acc.loaded
	t.mu.Unlock()
	var stored OpenAIStreamMarkerState
	if !loaded {
		account, err := s.accountRepo.GetByID(ctx, accountID)
		if err != nil {
			return err
		}
		stored = openAIStreamMarkerStateFromExtra(account.Extra)
	}
	t.mu.Lock()
	if !loaded {
		acc.merge(stored)
	}
	state := OpenAIStreamMarkerState{Models: make(map[string]OpenAIStreamMarkerModel, len(acc.models))}
	for name, m := range acc.models {
		state.Models[name] = m
	}
	t.mu.Unlock()
	return s.accountRepo.UpdateExtra(ctx, accountID, map[string]any{OpenAIStreamMarkerExtraKey: state})
}
