package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func runModelOverride(t *testing.T, header string) (string, bool, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var got string
	var ok bool
	var left string
	r.POST("/v1/responses", WithModelOverride(func(c *gin.Context) {
		got, ok = c.Request.Context().Value(ctxkey.ModelOverride).(string)
		left = c.Request.Header.Get(ModelOverrideHeader)
		c.Next()
	}), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	if header != "" {
		req.Header.Set(ModelOverrideHeader, header)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNoContent, w.Code)
	return got, ok, left
}

func TestModelOverride_MovesHeaderIntoContext(t *testing.T) {
	got, ok, left := runModelOverride(t, " gpt-6.2-sol ")
	require.True(t, ok)
	require.Equal(t, "gpt-6.2-sol", got)
	require.Empty(t, left, "header must not travel on")
}

func TestModelOverride_IgnoresAbsentOrMalformed(t *testing.T) {
	for _, h := range []string{"", "gpt 6", string(make([]byte, 200))} {
		_, ok, left := runModelOverride(t, h)
		require.False(t, ok, h)
		require.Empty(t, left)
	}
}
