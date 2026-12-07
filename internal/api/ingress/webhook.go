package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// handleWebhook receives an upstream task callback. The path token is the
// gateway job id.
func (s *Server) handleWebhook(c *gin.Context) {
	ctx := logx.WithTraceID(c.Request.Context(), c.Param("token"))
	job, err := s.Store.GetJob(ctx, c.Param("token"))
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	if protocol.JobStatus(job.Status).Terminal() {
		c.Status(http.StatusOK)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			c.Status(http.StatusRequestEntityTooLarge)
			return
		}
		c.Status(http.StatusBadRequest)
		return
	}

	cb := jobrunner.WebhookCallback{
		Text:    string(raw),
		Headers: requestHeaderMap(c.Request.Header),
		Query:   queryMap(c.Request.URL.Query()),
		Rest:    strings.TrimPrefix(c.Param("rest"), "/"),
	}
	// A non-JSON body is still handed to the adapter as text.
	var parsed any
	if json.Unmarshal(raw, &parsed) == nil {
		cb.Body = parsed
	}

	applied, err := s.Runner.Webhook(ctx, job, cb)
	switch {
	case errors.Is(err, jobrunner.ErrWebhookUnauthorized):
		c.Status(http.StatusUnauthorized)
		return
	case errors.Is(err, jobrunner.ErrWebhookNoHook):
		s.Log.Warn("webhook for adapter without onWebhook", "job", job.ID, "plugin", job.PluginID)
		c.Status(http.StatusNoContent)
		return
	case errors.Is(err, jobrunner.ErrWebhookNotTerminal):
		s.Log.Warn("webhook carried no terminal state", "job", job.ID)
		c.Status(http.StatusNoContent)
		return
	case err != nil:
		s.Log.Warn("webhook failed", "job", job.ID, "err", err)
		c.Status(http.StatusInternalServerError)
		return
	}
	if !applied {
		c.Status(http.StatusOK)
		return
	}
	c.Status(http.StatusNoContent)
}

func queryMap(q map[string][]string) map[string]string {
	out := make(map[string]string, len(q))
	for k, v := range q {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}
