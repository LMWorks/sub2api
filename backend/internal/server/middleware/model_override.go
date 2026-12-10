package middleware

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

// ModelOverrideHeader carries the model a fronting proxy (sub2api-tee) wants a
// request served with. It is taken off the request here, so it never reaches
// an upstream, and only ever narrows what is served: the channel accepts it
// only for a model priced no higher than the one the client asked for, and
// bills the request as the model the client asked for (see
// service.ChannelService.ResolveChannelMappingAndRestrict). A client that sends
// it itself can therefore only make its own requests worse, never cheaper.
const ModelOverrideHeader = "X-Sub2api-Model-Override"

const maxModelOverrideLen = 128

// ApplyModelOverride moves ModelOverrideHeader into the request context. It
// does not call c.Next, so it can run inside another middleware.
func ApplyModelOverride(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	raw := c.Request.Header.Get(ModelOverrideHeader)
	c.Request.Header.Del(ModelOverrideHeader)
	model := strings.TrimSpace(raw)
	if model == "" || len(model) > maxModelOverrideLen || strings.ContainsAny(model, " \t\r\n") {
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.ModelOverride, model))
}

// WithModelOverride runs ApplyModelOverride before next.
func WithModelOverride(next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		ApplyModelOverride(c)
		next(c)
	}
}
