package ingress

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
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
	writeJSON(c, 200, canonicalJob(job, res.PublicName))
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
	writeJSON(c, 200, canonicalJob(job, ""))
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
	// The adapter's content stage may hand back a signed/fresh URL; the stored
	// result is the fallback.
	if target, ok := s.Runner.Content(c.Request.Context(), job); ok && target.URL != "" {
		redirect(c, target.URL, http.StatusFound)
		return
	}
	var result struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(job.Result, &result)
	if len(result.URLs) == 0 {
		writeError(c, protocol.NewError(protocol.ClassModelNotFound, "no_content", "no artifact available"))
		return
	}
	redirect(c, result.URLs[0], http.StatusFound)
}

// handleVideoCancel forwards a cancel request through the adapter.
func (s *Server) handleVideoCancel(c *gin.Context) {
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
	if protocol.JobStatus(job.Status).Terminal() {
		writeJSON(c, 200, canonicalJob(job, ""))
		return
	}
	if ge := s.Runner.Cancel(c.Request.Context(), job); ge != nil {
		writeError(c, ge)
		return
	}
	job.Status = string(protocol.JobCanceled)
	writeJSON(c, 200, canonicalJob(job, ""))
}

// handleVideoCallback turns a webhook into an immediate poll trigger.
func (s *Server) handleVideoCallback(c *gin.Context) {
	// The token is the gateway job id, which embeds a random suffix. A callback
	// only wakes the poller; it never sets a status.
	job, err := s.Store.GetJob(c.Request.Context(), c.Param("token"))
	if err != nil {
		c.Status(http.StatusNoContent)
		return
	}
	_ = s.Store.BumpJob(c.Request.Context(), job.ID)
	c.Status(http.StatusNoContent)
}

// redirect answers with a status and a Location header.
func redirect(c *gin.Context, url string, status int) {
	c.Redirect(status, url)
}

func canonicalJob(job *store.AsyncJob, model string) map[string]any {
	out := map[string]any{
		"id": job.ID, "object": "video", "created_at": job.CreatedAt.Unix(),
		"status": job.Status, "progress": job.Progress, "model": model,
		"seconds": job.Seconds,
	}
	if job.Size != "" {
		out["size"] = job.Size
	}
	var result struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(job.Result, &result)
	if len(result.URLs) > 0 {
		out["url"] = result.URLs[0]
	}
	if len(job.Error) > 2 && string(job.Error) != "{}" {
		var e map[string]any
		if json.Unmarshal(job.Error, &e) == nil && len(e) > 0 {
			out["error"] = e
		}
	}
	if job.FinishedAt != nil {
		out["finished_at"] = job.FinishedAt.Unix()
	}
	return out
}
