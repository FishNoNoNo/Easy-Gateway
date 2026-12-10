package ingress

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file owns the task-shaped kinds. image and video are the same lifecycle
// — POST queues a task, GET reads the row, GET /content resolves an artifact —
// so they share one implementation and differ only by collection name.
//
// A task is created by the worker: POST returns the queued row at once.

// taskRoute describes one task collection.
type taskRoute struct {
	kind       protocol.Kind
	collection string // path segment, e.g. "videos"
}

var taskRoutes = []taskRoute{
	{kind: protocol.KindImage, collection: "images/generations"},
	{kind: protocol.KindVideo, collection: "videos"},
}

// mountTaskRoutes registers every task collection.
func (s *Server) mountTaskRoutes(v1 *gin.RouterGroup) {
	for _, tr := range taskRoutes {
		tr := tr
		v1.POST("/"+tr.collection, s.handleTaskCreate(tr))
		v1.GET("/"+tr.collection+"/:id", s.handleTaskGet(tr))
		v1.GET("/"+tr.collection+"/:id/content", s.handleTaskContent(tr))
	}
}

// handleTaskCreate is POST /v1/{collection}.
//
//	intake (in Create) → assemble body → beforeResponseClient
func (s *Server) handleTaskCreate(tr taskRoute) gin.HandlerFunc {
	return func(c *gin.Context) {
		auth, ge := s.authenticate(c)
		if ge != nil {
			writeError(c, ge)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
		req, ge := decodeCanonical(c, tr.kind)
		if ge != nil {
			writeError(c, ge)
			return
		}
		res, err := s.Router.Resolve(req.Model)
		if err != nil {
			writeError(c, protocol.AsGateway(err, "model_not_found"))
			return
		}
		if res.Kind != tr.kind {
			writeError(c, protocol.NewError(protocol.ClassCapability, "kind_mismatch",
				"model "+res.PublicName+" is "+string(res.Kind)+", "+tr.collection+" serves "+string(tr.kind)+" models"))
			return
		}
		traceID := newTraceID()
		ctx := logx.WithTraceID(c.Request.Context(), traceID)
		// Create runs this request's intake, reserves quota and writes the rows.
		out, ge := s.Runner.Create(ctx, jobrunner.CreateInput{
			TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID,
			PublicModel: res.PublicName,
			Resolution:  res,
			Req:         req,
		})
		if ge != nil {
			writeError(c, ge)
			return
		}
		// The task is queued; the worker makes the first upstream call. Intake
		// already ran, so open the ctx at the stage of the call in flight and
		// run only the response hook.
		tc := s.Runner.OpenTaskCtx(ctx, out.Job, clientDoc(c), jsengine.StageCreate)
		defer tc.Close()
		body := s.Runner.ResponseBody(out.Job, res.PublicName)
		patch, ge := tc.Respond()
		if ge != nil {
			writeError(c, ge)
			return
		}
		writeJSON(c, http.StatusOK, jobrunner.MergeBody(body, patch))
	}
}

// handleTaskGet is GET /v1/{collection}/{id}: the local row, never the upstream.
//
//	onClientRequest → assemble body → beforeResponseClient
func (s *Server) handleTaskGet(tr taskRoute) gin.HandlerFunc {
	return func(c *gin.Context) {
		auth, ge := s.authenticate(c)
		if ge != nil {
			writeError(c, ge)
			return
		}
		job, ge := s.ownedJob(c, auth, tr.kind)
		if ge != nil {
			writeError(c, ge)
			return
		}
		tc := s.Runner.OpenTaskCtx(c.Request.Context(), job, clientDoc(c), jsengine.StageQuery)
		defer tc.Close()
		if ge := tc.Intake(); ge != nil {
			writeError(c, ge)
			return
		}
		body := s.Runner.ResponseBody(job, job.PublicModel)
		patch, ge := tc.Respond()
		if ge != nil {
			writeError(c, ge)
			return
		}
		writeJSON(c, http.StatusOK, jobrunner.MergeBody(body, patch))
	}
}

// handleTaskContent is GET /v1/{collection}/{id}/content.
//
//	onClientRequest → beforeResponseClient → URL? download/302 : body + patch
func (s *Server) handleTaskContent(tr taskRoute) gin.HandlerFunc {
	return func(c *gin.Context) {
		auth, ge := s.authenticate(c)
		if ge != nil {
			writeError(c, ge)
			return
		}
		job, ge := s.ownedJob(c, auth, tr.kind)
		if ge != nil {
			writeError(c, ge)
			return
		}
		tc := s.Runner.OpenTaskCtx(c.Request.Context(), job, clientDoc(c), jsengine.StageContent)
		defer tc.Close()
		if ge := tc.Intake(); ge != nil {
			writeError(c, ge)
			return
		}
		// One response hook: it either names the artifact or patches the body.
		patch, ge := tc.Respond()
		if ge != nil {
			writeError(c, ge)
			return
		}
		if target := contentTargetOf(patch); target != nil {
			if target.Binary {
				s.proxyContent(c, target)
				return
			}
			redirect(c, target.URL, http.StatusFound)
			return
		}
		// A task that produced a plain URL needs no content stage.
		if urls := jobrunner.ResultURLs(job); len(urls) > 0 {
			redirect(c, urls[0], http.StatusFound)
			return
		}
		body := s.Runner.ResponseBody(job, job.PublicModel)
		writeJSON(c, http.StatusOK, jobrunner.MergeBody(body, patch))
	}
}

// contentTargetOf reads an artifact target out of a response-hook return.
func contentTargetOf(patch any) *jobrunner.ContentTarget {
	cd := jsengine.ContentOf(patch)
	if cd == nil || cd.URL == "" {
		return nil
	}
	return &jobrunner.ContentTarget{
		URL: cd.URL, Headers: cd.Headers, Filename: cd.Filename,
		ContentType: cd.ContentType, Binary: cd.Binary,
	}
}

// ownedJob resolves a task the caller may see. A task of another kind is
// reported as missing so one collection cannot read another's rows.
func (s *Server) ownedJob(c *gin.Context, auth *Auth, want protocol.Kind) (*store.AsyncJob, *protocol.GatewayError) {
	id := c.Param("id")
	job, err := s.Store.GetJob(c.Request.Context(), id)
	if err != nil {
		return nil, taskNotFound(want)
	}
	// Do not reveal another user's task.
	if job.UserID != "" && job.UserID != auth.UserID {
		return nil, taskNotFound(want)
	}
	if kind := s.Runner.KindOf(job); kind != "" && kind != string(want) {
		return nil, taskNotFound(want)
	}
	return job, nil
}

func taskNotFound(kind protocol.Kind) *protocol.GatewayError {
	return protocol.NewError(protocol.ClassModelNotFound, string(kind)+"_not_found", string(kind)+" not found")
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

// clientDoc is ctx.client.
func clientDoc(c *gin.Context) *jsengine.ClientDoc {
	return &jsengine.ClientDoc{
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Query: queryMap(c.Request.URL.Query()), Headers: requestHeaderMap(c.Request.Header),
	}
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
