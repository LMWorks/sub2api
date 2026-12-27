package service

import (
	"context"
	"log/slog"
	"time"
)

const (
	// cprQuotaPollInterval is how often schedulable CPR accounts are looked at.
	// Each one is queried only when its snapshot is older than
	// cprAccountSnapshotTTL, so CPR sees one admin read per account per TTL.
	cprQuotaPollInterval = 5 * time.Minute
	cprQuotaPollTimeout  = 15 * time.Second
	cprQuotaPollFirstRun = 30 * time.Second
)

// StartCPRQuotaPoller keeps the CPR quota view of every schedulable CPR account
// current. Accounts in use already get quota from response headers; this keeps
// an idle one from going stale (and neutral) for the scheduler, the part the
// account manager does for OAuth accounts. It reads CPR's admin API only and
// never asks CPR to refresh quota from OpenAI. The returned function stops it.
func (s *AccountUsageService) StartCPRQuotaPoller() (stop func()) {
	if s == nil || s.accountRepo == nil || s.cprQuotaService == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		timer := time.NewTimer(cprQuotaPollFirstRun)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			s.pollCPRQuotas(ctx)
			timer.Reset(cprQuotaPollInterval)
		}
	}()
	return cancel
}

func (s *AccountUsageService) pollCPRQuotas(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, cprQuotaPollTimeout)
	accounts, err := s.accountRepo.ListSchedulableByPlatform(listCtx, PlatformOpenAI)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("cpr quota poll: list accounts failed", "error", err)
		}
		return
	}
	for i := range accounts {
		if ctx.Err() != nil {
			return
		}
		account := &accounts[i]
		if !account.IsCPR() {
			continue
		}
		s.pollCPRQuota(ctx, account)
	}
}

func (s *AccountUsageService) pollCPRQuota(ctx context.Context, account *Account) {
	pollCtx, cancel := context.WithTimeout(ctx, cprQuotaPollTimeout)
	defer cancel()
	unlock := s.lockCPRSnapshot(account.ID)
	defer unlock()
	_, snapshot, err := s.refreshCPRSnapshotLocked(pollCtx, account, false)
	if err != nil {
		if ctx.Err() == nil {
			slog.Debug("cpr quota poll: account skipped", "account_id", account.ID, "error", err)
		}
		return
	}
	if snapshot != nil && snapshot.QueryError != "" {
		slog.Debug("cpr quota poll: query failed", "account_id", account.ID, "error", snapshot.QueryError)
	}
}
