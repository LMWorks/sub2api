package service

import (
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	FallbackModeNone   = "none"
	FallbackModeProxy  = "proxy"
	FallbackModeDirect = "direct"
)

// ProxyUsernameAccountID in a proxy's username stands for the account a request
// goes out for, so that one proxy row can give every account its own identity
// at an upstream proxy that picks the egress by username.
const ProxyUsernameAccountID = "{account_id}"

type Proxy struct {
	ID             int64
	Name           string
	Protocol       string
	Host           string
	Port           int
	Username       string
	Password       string
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ExpiresAt      *time.Time
	FallbackMode   string
	BackupProxyID  *int64
	ExpiryWarnDays int

	// accountID fills ProxyUsernameAccountID, see ForAccount. It is not
	// serialized: whoever decodes an account binds its proxy again.
	accountID int64
}

// ForAccount returns the proxy as the account uses it. A shadow shares its
// parent's upstream login, so it shares the parent's identity too. A proxy
// without the placeholder is returned as is; others are copied, since several
// accounts may hold the same loaded row.
func (p *Proxy) ForAccount(account *Account) *Proxy {
	if p == nil || account == nil || !strings.Contains(p.Username, ProxyUsernameAccountID) {
		return p
	}
	bound := *p
	bound.accountID = account.ID
	if account.ParentAccountID != nil {
		bound.accountID = *account.ParentAccountID
	}
	return &bound
}

func (p *Proxy) IsActive() bool {
	return p.Status == StatusActive
}

// IsExpired 报告代理是否已过期（基于 expires_at，与 status 无关）。
func (p *Proxy) IsExpired(now time.Time) bool {
	return p.ExpiresAt != nil && !p.ExpiresAt.After(now)
}

// URL is the address to dial. With no account bound (a proxy test, a login
// before the account exists) ProxyUsernameAccountID becomes 0.
func (p *Proxy) URL() string {
	u := &url.URL{
		Scheme: p.Protocol,
		Host:   net.JoinHostPort(p.Host, strconv.Itoa(p.Port)),
	}
	if p.Username != "" && p.Password != "" {
		u.User = url.UserPassword(
			strings.ReplaceAll(p.Username, ProxyUsernameAccountID, strconv.FormatInt(p.accountID, 10)),
			p.Password,
		)
	}
	return u.String()
}

type ProxyWithAccountCount struct {
	Proxy
	AccountCount   int64
	LatencyMs      *int64
	LatencyStatus  string
	LatencyMessage string
	IPAddress      string
	Country        string
	CountryCode    string
	Region         string
	City           string
	QualityStatus  string
	QualityScore   *int
	QualityGrade   string
	QualitySummary string
	QualityChecked *int64
	LatencyChecked *time.Time
}

type ProxyAccountSummary struct {
	ID       int64
	Name     string
	Platform string
	Type     string
	Notes    *string
}
