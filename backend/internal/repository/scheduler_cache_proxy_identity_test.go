package repository

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestDecodeCachedAccountBindsProxyIdentity(t *testing.T) {
	account := &service.Account{ID: 51}
	account.Proxy = (&service.Proxy{Protocol: "socks5h", Host: "h", Port: 1083, Username: "acc-{account_id}", Password: "pw"}).ForAccount(account)
	payload, err := json.Marshal(account)
	require.NoError(t, err)

	decoded, err := decodeCachedAccountPayload(string(payload))
	require.NoError(t, err)
	require.Equal(t, "socks5h://acc-51:pw@h:1083", decoded.Proxy.URL())

	decoded, err = decodeCachedAccountPayload(`{"ID":52}`)
	require.NoError(t, err)
	require.Nil(t, decoded.Proxy)
}
