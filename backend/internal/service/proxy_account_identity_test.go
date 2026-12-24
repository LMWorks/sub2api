package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type accountIdentityProxyRepo struct {
	ProxyRepository
	proxy *Proxy
}

func (r accountIdentityProxyRepo) GetByID(context.Context, int64) (*Proxy, error) {
	return r.proxy, nil
}

func identityProxy() *Proxy {
	return &Proxy{ID: 7, Protocol: "socks5h", Host: "100.64.0.1", Port: 1083, Username: "acc-{account_id}", Password: "pw"}
}

func TestProxyForAccountFillsUsername(t *testing.T) {
	proxy := identityProxy()
	parentID := int64(51)

	require.Equal(t, "socks5h://acc-51:pw@100.64.0.1:1083", proxy.ForAccount(&Account{ID: 51}).URL())
	require.Equal(t, "socks5h://acc-52:pw@100.64.0.1:1083", proxy.ForAccount(&Account{ID: 52}).URL())
	require.Equal(t, "socks5h://acc-51:pw@100.64.0.1:1083", proxy.ForAccount(&Account{ID: 99, ParentAccountID: &parentID}).URL())

	// The shared row keeps its template and stays unbound.
	require.Equal(t, "acc-{account_id}", proxy.ForAccount(&Account{ID: 51}).Username)
	require.Equal(t, "socks5h://acc-0:pw@100.64.0.1:1083", proxy.URL())
}

func TestProxyForAccountLeavesOtherProxiesAlone(t *testing.T) {
	proxy := &Proxy{Protocol: "http", Host: "h", Port: 1, Username: "fixed", Password: "pw"}
	require.Same(t, proxy, proxy.ForAccount(&Account{ID: 51}))
	require.Same(t, proxy, proxy.ForAccount(nil))
	require.Nil(t, (*Proxy)(nil).ForAccount(&Account{ID: 51}))
}

// Requests, token refreshes and quota queries of one account must leave through
// the same identity, whether the proxy came with the account or is looked up.
func TestAccountProxyLookupsShareOneIdentity(t *testing.T) {
	ctx := context.Background()
	const want = "socks5h://acc-51:pw@100.64.0.1:1083"
	proxyID := int64(7)
	repo := accountIdentityProxyRepo{proxy: identityProxy()}
	account := func() *Account { return &Account{ID: 51, ProxyID: &proxyID} }

	loaded := account()
	loaded.Proxy = identityProxy()
	got, err := resolveBoundProxyURL(ctx, nil, loaded)
	require.NoError(t, err)
	require.Equal(t, want, got)

	got, err = resolveBoundProxyURL(ctx, repo, account())
	require.NoError(t, err)
	require.Equal(t, want, got)

	_, err = resolveBoundProxyURL(ctx, nil, account())
	require.Error(t, err, "a binding that cannot be resolved must not become a direct connection")

	got, err = (&GrokOAuthService{proxyRepo: repo}).accountProxyURL(ctx, &proxyID, account())
	require.NoError(t, err)
	require.Equal(t, want, got)

	require.Equal(t, want, (&GrokQuotaService{proxyRepo: repo}).resolveProxyURL(ctx, account()))
	require.Equal(t, want, (&CNProviderQuotaService{proxyRepo: repo}).resolveProxyURL(ctx, account()))
	require.Equal(t, want, (&CNProviderBalanceService{proxyRepo: repo}).resolveProxyURL(ctx, account()))
	require.Equal(t, want, (&AntigravityQuotaFetcher{proxyRepo: repo}).GetProxyURL(ctx, account()))
}
