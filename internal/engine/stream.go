package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// sseFrame is one parsed SSE event.
type sseFrame struct {
	event string
	data  []byte
}

// handleStream processes a streaming upstream response. The returned Result's
// Stream channel must be drained by the caller; usage is accumulated into
// costs as frames pass.
func (e *Engine) handleStream(ctx context.Context, cancel context.CancelFunc, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, km auth.KeyMaterial, resp *http.Response, sess *jsengine.Session, rec *store.Request, costs *costState) Result {
	ch := make(chan protocol.StreamEvent, 64)
	rec.TTFBMs = 0

	// Upstream request cycle closes (afterRequest), then the client response
	// side opens (beforeResponse). Settlement hooks run when the stream ends.
	if sess != nil {
		_ = sess.SetCtxField("response", &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header)})
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterRequest"); ge != nil {
			// No stream loop runs for this attempt, so persist here.
			markStreamError(rec, ge.Code, ge.Message)
			rec.HTTPStatus = ge.HTTPStatus
			sess.Release()
			resp.Body.Close()
			close(ch)
			pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			e.finishStream(pctx, req, cand, costs, rec, nil)
			pcancel()
			return Result{Status: rec.HTTPStatus, Header: http.Header{}, Stream: ch}
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeResponse"); ge != nil {
			markStreamError(rec, ge.Code, ge.Message)
			rec.HTTPStatus = ge.HTTPStatus
			sess.Release()
			resp.Body.Close()
			close(ch)
			pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			e.finishStream(pctx, req, cand, costs, rec, nil)
			pcancel()
			return Result{Status: rec.HTTPStatus, Header: http.Header{}, Stream: ch}
		}
	}

	go e.streamLoop(ctx, cancel, req, lp, spec, cand, ep, resp, sess, rec, costs, ch)
	return Result{Status: resp.StatusCode, Header: http.Header{"Content-Type": {"text/event-stream"}}, Stream: ch}
}

func geStatus(err error) int {
	return protocol.AsGateway(err, "stream").HTTPStatus
}

func (e *Engine) streamLoop(ctx context.Context, cancel context.CancelFunc, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, resp *http.Response, sess *jsengine.Session, rec *store.Request, costs *costState, out chan<- protocol.StreamEvent) {
	// Registered first so it fires last, after the channel is closed and the
	// body released: the client gets EOF without waiting on the database. The
	// detached context keeps the write alive after the attempt is cancelled.
	defer func() {
		// onStreamEnd sees the stream close, whether it ended normally, was
		// canceled, or failed. It runs before usage is folded and settled.
		if sess != nil {
			if ret, ge := jsengine.CallHook(sess, spec.BaseURL, "onStreamEnd"); ge == nil {
				e.emitStreamResult(out, ret, costs)
			}
		}
		e.readStreamUsage(sess, costs)
		pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer pcancel()
		e.finishStream(pctx, req, cand, costs, rec, sess)
	}()
	defer close(out)
	defer resp.Body.Close()
	if cancel != nil {
		defer cancel()
	}
	if sess != nil {
		defer sess.Release()
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)

	var converter *endpoint.AnthropicSSE
	if ep.FormatOrDefault() == "anthropic" {
		converter = endpoint.NewAnthropicSSE(cand.Model.UpstreamName())
	}

	// TTFB is measured from Do(), not from here: by the time the headers are
	// back the first frame is usually already buffered.
	start := req.StartedAt
	if start.IsZero() {
		start = e.cfg.Clock.Now()
	}
	firstByte := true
	heartbeat := time.NewTicker(e.cfg.Heartbeat)
	defer heartbeat.Stop()

	// Passthrough usage is scanned only when the adapter declares streamUsage.
	usagePath := endpoint.EffectiveUsagePath(cand.Model, ep)
	scanUsage := endpoint.EffectiveBool(cand.Model.StreamUsage, ep.StreamUsage)
	jsStream := sess != nil && sess.Has("onStreamEvent")

	frames := make(chan sseFrame, 16)
	go readSSE(ctx, scanner, frames)

	// onStreamStart sees the stream open, before any frame.
	if sess != nil {
		ret, ge := jsengine.CallHook(sess, spec.BaseURL, "onStreamStart")
		if ge != nil {
			markStreamError(rec, ge.Code, ge.Message)
			out <- protocol.StreamEvent{Event: "error", Data: []byte(`{"error":{"code":"adapter_on_stream_start","type":"gateway_error"}}`)}
			return
		}
		if e.emitStreamResult(out, ret, costs) {
			e.readStreamUsage(sess, costs)
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			// The client went away mid-stream. This loop owns persistence.
			if rec.Status == "" || rec.Status == "pending" {
				rec.Status = "canceled"
				rec.HTTPStatus = 499 // nginx's "client closed request"
				// Not a gateway fault, but also not a success.
				rec.ErrorScope = string(protocol.ScopeClient)
				rec.ErrorCode = "client_disconnected"
			}
			return
		case <-heartbeat.C:
			select {
			case out <- protocol.StreamEvent{Event: "", Data: []byte(": ping")}:
			default:
			}
		case f, ok := <-frames:
			if !ok {
				return
			}
			if firstByte {
				rec.TTFBMs = int(time.Since(start).Milliseconds())
				firstByte = false
			}

			// Anthropic conversion applies unless JS stream hooks took over.
			if converter != nil && !jsStream {
				outs, done, err := converter.Handle(f.event, f.data)
				if err != nil {
					markStreamError(rec, "upstream_stream_interrupted", "stream parse failed")
					out <- protocol.StreamEvent{Event: "error", Data: []byte(`{"error":{"code":"upstream_stream_interrupted","type":"gateway_error","message":"stream parse failed"}}`)}
					return
				}
				for _, o := range outs {
					out <- protocol.StreamEvent{Data: o}
				}
				if done {
					costs.usage.Add(converter.Usage())
					return
				}
				continue
			}

			// JS conversion session.
			if jsStream {
				ev := map[string]any{"event": f.event, "data": string(f.data)}
				var parsed any
				if json.Unmarshal(f.data, &parsed) == nil {
					ev["json"] = parsed
				}
				ret, err := sess.CallEvent("onStreamEvent", ev)
				if err != nil {
					markStreamError(rec, "adapter_stream_error", err.Error())
					out <- protocol.StreamEvent{Event: "error", Data: []byte(`{"error":{"code":"adapter_stream_error","type":"gateway_error"}}`)}
					return
				}
				if done := e.emitStreamResult(out, ret, costs); done {
					e.readStreamUsage(sess, costs)
					return
				}
				continue
			}

			// Byte passthrough. Optionally scan usage.
			out <- protocol.StreamEvent{Event: f.event, Data: f.data}
			if scanUsage {
				e.maybeScanUsage(f.data, usagePath, costs)
			}
		}
	}
}

// markStreamError records a mid-stream failure. The client already has a 200
// status by then, so only the record and the error event reflect it.
func markStreamError(rec *store.Request, code, msg string) {
	rec.Status = "error"
	rec.ErrorScope = string(protocol.ScopeUpstream)
	rec.ErrorCode = code
	rec.ErrorMsg = truncate(msg, 1024)
}

// emitStreamResult writes one hook return value, folds any usage it carries
// into costs, and reports whether the hook asked to end the stream.
func (e *Engine) emitStreamResult(out chan<- protocol.StreamEvent, ret any, costs *costState) bool {
	m, ok := ret.(map[string]any)
	if !ok {
		return false
	}
	if emits, ok := m["emit"].([]any); ok {
		for _, item := range emits {
			b, err := json.Marshal(item)
			if err != nil {
				continue
			}
			out <- protocol.StreamEvent{Data: b}
		}
	}
	if um, ok := m["usage"].(map[string]any); ok {
		mergeUsage(&costs.usage, um)
	}
	if d, ok := m["done"].(bool); ok {
		return d
	}
	return false
}

func (e *Engine) readStreamUsage(sess *jsengine.Session, costs *costState) {
	if sess == nil {
		return
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil || rb.Usage == nil {
		return
	}
	mergeUsage(&costs.usage, rb.Usage)
}

// maybeScanUsage extracts a trailing usage object from a passthrough frame
// without altering it. path names where the object lives in the event (usually
// "usage"); an absent path falls back to the top-level field.
func (e *Engine) maybeScanUsage(data []byte, path *provider.UsagePath, costs *costState) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return
	}
	key := "usage"
	if path != nil && path.StreamEvent != "" {
		key = path.StreamEvent
	}
	v, ok := lookupPath(doc, key)
	if !ok || v == nil {
		// Anthropic's message_delta puts usage flat on the event.
		v, _ = doc["usage"]
	}
	um, ok := v.(map[string]any)
	if !ok || um == nil {
		return
	}
	var u protocol.Usage
	mergeUsage(&u, um)
	if u.Input == 0 && u.Output == 0 {
		return
	}
	// Frames repeat cumulative usage, so replace rather than add.
	costs.usage.Input = u.Input
	costs.usage.Output = u.Output
	costs.usage.Cached = u.Cached
	costs.usage.CacheWrite = u.CacheWrite
	costs.usage.Reasoning = u.Reasoning
}

// finishStream persists the final state of a streaming request once TTFB,
// usage and cost are known. Do() skips persistence for a handed-off stream.
func (e *Engine) finishStream(ctx context.Context, req Request, cand router.Candidate, costs *costState, rec *store.Request, sess *jsengine.Session) {
	// Settlement runs at the end of the stream whether or not the client is
	// still attached. The adapter's beforeSettle gets the last word on price.
	if sess != nil {
		modelCurrency, modelRate := e.modelCurrency(cand)
		if ret, rate, err := e.runSettleHooks(ctx, sess, &costs.usage, modelCurrency, modelRate); err != nil {
			e.cfg.Log.Warn("adapter beforeSettle", "err", err, "trace_id", rec.TraceID)
		} else if ret != nil {
			costs.actual = ret.Micros
			costs.settleOverride = true
			costs.quoteFXRate = rate
		}
	}

	e.settle(ctx, cand, costs)

	now := e.cfg.Clock.Now()
	rec.LatencyMs = int(now.Sub(rec.CreatedAt).Milliseconds())
	rec.FinishedAt = &now
	if rec.Status == "" || rec.Status == "pending" {
		rec.Status = "success"
	}
	if err := e.finalize(ctx, req, rec, costs, true); err != nil {
		e.cfg.Log.Warn("persist streamed request", "err", err, "trace_id", rec.TraceID)
	}
	e.cfg.Log.Debug("stream finished", "trace_id", rec.TraceID,
		"input", rec.InputTokens, "output", rec.OutputTokens,
		"ttfb_ms", rec.TTFBMs, "cost_micros", rec.CostMicros)
}

// readSSE parses an SSE byte stream into (event, data) frames. Multi-line
// data is joined with newlines as the SSE spec requires.
func readSSE(ctx context.Context, scanner *bufio.Scanner, out chan<- sseFrame) {
	defer close(out)
	var event string
	var data []string
	flush := func() bool {
		if len(data) == 0 && event == "" {
			return true
		}
		payload := strings.Join(data, "\n")
		ev := event
		event, data = "", data[:0]
		select {
		case out <- sseFrame{event: ev, data: []byte(payload)}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if !flush() {
				return
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // comment
		}
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(line[len("event:"):])
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
	}
	flush()
}
