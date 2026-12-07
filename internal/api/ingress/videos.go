package ingress

import (
	"context"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// handleVideoCreate starts an async task.
func (s *Server) handleVideoCreate(c *gin.Context) {
	auth, ge := s.authenticate(c)
	if ge != nil {
		writeError(c, ge)
		return
	}
	req, ge := decodeCanonical(c, protocol.KindVideo)
	if ge != nil {
		writeError(c, ge)
		return
	}
	res, err := s.Router.Resolve(req.Model)
	if err != nil {
		writeError(c, protocol.AsGateway(err, "model_not_found"))
		return
	}
	if res.Kind != protocol.KindVideo {
		writeError(c, protocol.NewError(protocol.ClassCapability, "kind_mismatch",
			"model "+res.PublicName+" is "+string(res.Kind)+", /v1/videos serves video models"))
		return
	}
	if len(res.Groups) == 0 || len(res.Groups[0]) == 0 {
		writeError(c, protocol.NewError(protocol.ClassModelNotFound, "no_target", "model has no target"))
		return
	}
	cand := res.Groups[0][0]
	traceID := newTraceID()
	job, ge := s.Runner.Create(logx.WithTraceID(c.Request.Context(), traceID), jobrunner.CreateInput{
		TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID,
		PublicModel: res.PublicName,
		Cand: jobrunner.ProviderModelRef{Host: cand.ProviderID, Plugin: cand.PluginID, Model: cand.ModelID},
		Req:  req,
	})
	if ge != nil {
		writeError(c, ge)
		return
	}
	s.writeTask(c, logx.WithTraceID(c.Request.Context(), traceID), job, res.PublicName)
}

// writeTask renders one task for the client call in flight.
func (s *Server) writeTask(c *gin.Context, reqCtx context.Context, job *store.AsyncJob, model string) {
	status, body, ge := s.Runner.RenderTaskFor(reqCtx, job, clientDoc(c), model)
	if ge != nil {
		writeError(c, ge)
		return
	}
	c.Data(status, "application/json; charset=utf-8", body)
}

// clientDoc is ctx.client.
func clientDoc(c *gin.Context) *jsengine.ClientDoc {
	return &jsengine.ClientDoc{
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Query: queryMap(c.Request.URL.Query()), Headers: requestHeaderMap(c.Request.Header),
	}
}

// handleVideoGet reads local state.
func (s *Server) handleVideoGet(c *gin.Context) {
	auth, ge := s.authenticate(c)
	if ge != nil {
		writeError(c, ge)
		return
	}
	job, ge := s.ownedJob(c, auth)
	if ge != nil {
		writeError(c, ge)
		return
	}
	s.writeTask(c, c.Request.Context(), job, job.PublicModel)
}

func (s *Server) ownedJob(c *gin.Context, auth *Auth) (*store.AsyncJob, *protocol.GatewayError) {
	id := c.Param("id")
	job, err := s.Store.GetJob(c.Request.Context(), id)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "video_not_found", "video not found")
	}
	// Do not reveal another user's task.
	if job.UserID != "" && job.UserID != auth.UserID {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "video_not_found", "video not found")
	}
	return job, nil
}

// handleVideoContent serves the artifact.
func (s *Server) handleVideoContent(c *gin.Context) {
	auth, ge := s.authenticate(c)
	if ge != nil {
		writeError(c, ge)
		return
	}
	job, ge := s.ownedJob(c, auth)
	if ge != nil {
		writeError(c, ge)
		return
	}
	if target, ok := s.Runner.Content(c.Request.Context(), job, clientDoc(c)); ok && target.URL != "" {
		if target.Binary {
			s.proxyContent(c, target)
			return
		}
		redirect(c, target.URL, http.StatusFound)
		return
	}
	s.writeTask(c, c.Request.Context(), job, job.PublicModel)
}

// proxyContent streams an artifact from the upstream through the gateway.
func (s *Server) proxyContent(c *gin.Context, target *jobrunner.ContentTarget) {
	resp, ge := s.Runner.OpenContent(c.Request.Context(), target)
	if ge != nil {
		writeError(c, ge)
		return
	}
	defer resp.Body.Close()

	ct := target.ContentType
	if ct == "" {
		ct = resp.Header.Get("Content-Type")
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	c.Header("Content-Type", ct)
	if target.Filename != "" {
		c.Header("Content-Disposition", `attachment; filename="`+target.Filename+`"`)
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		c.Header("Content-Length", cl)
	}
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, resp.Body)
}

// requestHeaderMap flattens headers to the first value each.
func requestHeaderMap(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// redirect answers with a status and a Location header.
func redirect(c *gin.Context, url string, status int) {
	c.Redirect(status, url)
}

