package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/auth"
	"github.com/FishNoNoNo/Easy-Gateway/internal/endpoint"
	"github.com/FishNoNoNo/Easy-Gateway/internal/jsengine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// sseFrame is one parsed SSE event.
type sseFrame struct {
	event string
	data  []byte
}

// handleStream processes a streaming upstream response. The returned Result's
// Stream channel must be drained by the caller; usage is accumulated into
// costs as frames pass.
//
// The hook order on the response side is:
//
//	beforeResponseClient (headers are known, body has not started)
//	  → frames are proxied to the client
//	  → beforeSettle at the end
//
// beforeResponseClient runs before the first byte, so its body can only turn
// an error status into a proper error; the stream itself is passed through.
func (e *Engine) handleStream(ctx context.Context, cancel context.CancelFunc, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, km auth.KeyMaterial, resp *http.Response, sess *jsengine.Session, rec *store.Request, costs *costState) Result {
	ch := make(chan protocol.StreamEvent, 64)
	rec.TTFBMs = 0

	// The client response side opens once the upstream headers are in. The
	// stream has not started, so ctx.response carries status and headers only.
	if sess != nil {
		_ = sess.SetCtxField("response", &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header)})
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeResponse); ge != nil {
			markStreamError(rec, ge.Code, ge.Message, ge.RawBody)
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

	go e.streamLoop(ctx, cancel, req, spec, cand, ep, resp, sess, rec, costs, ch)
	res := Result{Status: resp.StatusCode, Header: http.Header{"Content-Type": {"text/event-stream"}}, Stream: ch}
	if f := ep.FormatOrDefault(); f != "openai" && f == req.Req.ClientFormat {
		// Frames pass through untouched, so they are already native to the client.
		res.NativeClientFormat = f
	}
	return res
}

func geStatus(err error) int {
	return protocol.AsGateway(err, "stream").HTTPStatus
}

func (e *Engine) streamLoop(ctx context.Context, cancel context.CancelFunc, req Request, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, resp *http.Response, sess *jsengine.Session, rec *store.Request, costs *costState, out chan<- protocol.StreamEvent) {
	// Registered first so it fires last: the client gets EOF without waiting on
	// the database. Settlement runs after the stream closes, on the same
	// session; it must run before the session is released.
	defer func() {
		pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		e.finishStream(pctx, req, cand, costs, rec, sess)
		pcancel()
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

	// A same-format request streams the upstream's native frames straight to
	// the client: converting them to canonical chat and back would lose fields
	// the canonical chunk shape has no slot for.
	converter := endpoint.NewStreamConverter(ep.FormatOrDefault(), cand.Model.UpstreamName())
	if ep.FormatOrDefault() == req.Req.ClientFormat {
		converter = nil
	}
	// A converted stream reports usage through the converter, not a scannable
	// frame. Capture it on every exit, so an upstream that closes without its
	// terminal event still bills what it streamed.
	if converter != nil {
		defer func() {
			if u := converter.Usage(); u.Input != 0 || u.Output != 0 || len(u.RawUsage) > 0 {
				costs.usage.Input = u.Input
				costs.usage.Output = u.Output
				costs.usage.Cached = u.Cached
				costs.usage.CacheWrite = u.CacheWrite
				costs.usage.Reasoning = u.Reasoning
				if len(u.RawUsage) > 0 {
					costs.usage.RawUsage = u.RawUsage
				}
			}
		}()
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
	// idle fires when no frame has arrived for StreamIdle. Closing the upstream
	// body unblocks the scanner, and the loop marks the record as an interrupted
	// stream rather than a success. This is what bounds a stalled generation:
	// the request context itself is only bounded by the client's budget.
	idle := time.NewTimer(e.cfg.StreamIdle)
	defer idle.Stop()

	// Passthrough usage is scanned when the adapter declares streamUsage. A
	// same-format stream is native to the client, so its usage also has to be
	// scanned — nothing converted it into a canonical frame first.
	usagePath := endpoint.EffectiveUsagePath(cand.Model, ep)
	scanUsage := endpoint.EffectiveBool(cand.Model.StreamUsage, ep.StreamUsage) ||
		(ep.FormatOrDefault() == req.Req.ClientFormat && ep.FormatOrDefault() != "openai")

	frames := make(chan sseFrame, 16)
	readErr := make(chan error, 1)
	go readSSE(ctx, scanner, frames, readErr)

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
		case <-idle.C:
			// No frame for a full idle window. Closing the body stops the read
			// goroutine; the record says the stream was interrupted so a billing
			// pass can still see what arrived and the client is not left hanging
			// on a connection that will never produce anything.
			markStreamError(rec, "upstream_stream_idle", "no upstream frame within the idle window", nil)
			select {
			case out <- protocol.StreamEvent{Event: "error", Data: []byte(
				`{"error":{"code":"upstream_stream_idle","type":"gateway_error","message":"upstream stopped producing tokens"}}`)}:
			default:
			}
			finalizeStream(converter, out)
			return
		case <-heartbeat.C:
			select {
			case out <- protocol.StreamEvent{Comment: "ping"}:
			default:
			}
		case f, ok := <-frames:
			if !ok {
				// The read goroutine closed the channel. An EOF leaves a converted
				// stream incomplete unless the converter emits its terminal frame,
				// and a client waiting for [DONE] would hang; an error means the
				// upstream body ended mid-frame, which must be recorded, not
				// reported as success.
				select {
				case rerr := <-readErr:
					markStreamError(rec, "upstream_stream_interrupted",
						"upstream stream read failed: "+rerr.Error(), nil)
					return
				default:
				}
				finalizeStream(converter, out)
				return
			}
			idle.Reset(e.cfg.StreamIdle)
			if firstByte {
				rec.TTFBMs = int(time.Since(start).Milliseconds())
				firstByte = false
			}

			// Anthropic conversion is Go-native; adapters never see frames.
			if converter != nil {
				outs, done, err := converter.Handle(f.event, f.data)
				if err != nil {
					markStreamError(rec, "upstream_stream_interrupted", "stream parse failed", f.data)
					out <- protocol.StreamEvent{Event: "error", Data: []byte(`{"error":{"code":"upstream_stream_interrupted","type":"gateway_error","message":"stream parse failed"}}`)}
					return
				}
				for _, o := range outs {
					out <- protocol.StreamEvent{Data: o}
				}
				if done {
					return
				}
				continue
			}

			// Byte passthrough.
			out <- protocol.StreamEvent{Event: f.event, Data: f.data}
			if scanUsage {
				e.maybeScanUsage(f.data, usagePath, costs)
			}
		}
	}
}

// finalizeStream completes a converted stream on EOF. The upstream may close
// without its protocol's terminal event (a proxy timeout, a truncated body),
// and a client waiting for [DONE] or message_stop would then hang. The
// converter emits whatever it still owes; a stream that already ended returns
// nothing.
func finalizeStream(converter endpoint.StreamConverter, out chan<- protocol.StreamEvent) {
	if converter == nil {
		return
	}
	for _, o := range converter.Finalize() {
		out <- protocol.StreamEvent{Data: o}
	}
}

// formatOf reads the wire format off the resolved spec's first endpoint.
func formatOf(spec *provider.Spec) string {
	if spec == nil || len(spec.Models) == 0 {
		return "openai"
	}
	eps := spec.Models[0].EffectiveEndpoints()
	if len(eps) == 0 {
		return "openai"
	}
	return eps[0].FormatOrDefault()
}

// markStreamError records a mid-stream failure. The client already has a 200
// status by then, so only the record and the error event reflect it.
func markStreamError(rec *store.Request, code, msg string, raw []byte) {
	rec.Status = "error"
	rec.ErrorScope = string(protocol.ScopeUpstream)
	rec.ErrorCode = code
	rec.ErrorMsg = truncate(msg, 1024)
	rec.ErrorBody = protocol.RecordBody(raw)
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
	if v == nil {
		// Anthropic's message_start nests it under message.usage.
		if msg, ok := doc["message"].(map[string]any); ok {
			v = msg["usage"]
		}
	}
	// Responses puts it one level down on response.completed.
	if v == nil {
		if resp, ok := doc["response"].(map[string]any); ok {
			v = resp["usage"]
		}
	}
	um, ok := v.(map[string]any)
	if !ok || um == nil {
		return
	}
	// Keep the frame's usage object unmodified so fields the canonical shape
	// does not map survive to ctx.usage.rawUsage.
	costs.usage.RawUsage = um
	var u protocol.Usage
	switch {
	case hasKey(um, "prompt_tokens"):
		// OpenAI chat: the canvas default.
		mergeUsage(&u, um)
	case hasKey(um, "cache_read_input_tokens"), hasKey(um, "cache_creation_input_tokens"):
		// Anthropic: cache tokens are reported outside input_tokens, and the
		// canonical Usage counts them as part of Input.
		u.Output = intField(um, "output_tokens")
		if hasKey(um, "cache_read_input_tokens") {
			u.Cached = intField(um, "cache_read_input_tokens")
		}
		if hasKey(um, "cache_creation_input_tokens") {
			u.CacheWrite = intField(um, "cache_creation_input_tokens")
		}
		if hasKey(um, "input_tokens") {
			// A frame that reports input_tokens but omits a cache counter must
			// not subtract the cache share already accumulated from it.
			cached, cacheWrite := costs.usage.Cached, costs.usage.CacheWrite
			if hasKey(um, "cache_read_input_tokens") {
				cached = u.Cached
			}
			if hasKey(um, "cache_creation_input_tokens") {
				cacheWrite = u.CacheWrite
			}
			u.Input = intField(um, "input_tokens") + cached + cacheWrite
		}
	default:
		// Responses names the same counters input_tokens/output_tokens.
		if hasKey(um, "input_tokens") {
			u.Input = intField(um, "input_tokens")
		}
		if hasKey(um, "output_tokens") {
			u.Output = intField(um, "output_tokens")
		}
		if d, ok := um["input_tokens_details"].(map[string]any); ok {
			u.Cached = intField(d, "cached_tokens")
		}
		if d, ok := um["output_tokens_details"].(map[string]any); ok {
			u.Reasoning = intField(d, "reasoning_tokens")
		}
	}
	// Frames repeat cumulative usage, but not every frame carries every
	// counter: Anthropic's message_delta reports output_tokens alone after
	// message_start already reported the input and cache counters. Only the
	// counters a frame actually reports replace the accumulated ones, or a
	// later partial frame would erase the earlier totals.
	if u.Input != 0 {
		costs.usage.Input = u.Input
	}
	if u.Output != 0 {
		costs.usage.Output = u.Output
	}
	if u.Cached != 0 {
		costs.usage.Cached = u.Cached
	}
	if u.CacheWrite != 0 {
		costs.usage.CacheWrite = u.CacheWrite
	}
	if u.Reasoning != 0 {
		costs.usage.Reasoning = u.Reasoning
	}
}

// hasKey reports whether m has a non-nil entry for key.
func hasKey(m map[string]any, key string) bool {
	v, ok := m[key]
	return ok && v != nil
}

// intField reads an integer-ish JSON number from a map.
func intField(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// finishStream persists the final state of a streaming request once TTFB,
// usage and cost are known. Do() skips persistence for a handed-off stream.
func (e *Engine) finishStream(ctx context.Context, req Request, cand router.Candidate, costs *costState, rec *store.Request, sess *jsengine.Session) {
	// Settlement runs at the end of the stream whether or not the client is
	// still attached. beforeSettle gets the last word on price.
	modelCurrency, modelRate := e.modelCurrency(ctx, cand)
	if q, rate, err := e.runSettleHook(ctx, sess, &costs.usage, modelCurrency, modelRate); err == nil && q != nil {
		costs.actual = q.Micros
		costs.settleOverride = true
		costs.quoteFXRate = rate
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
// data is joined with newlines as the SSE spec requires. A read error is
// reported on the err channel before the frame channel closes, so the loop can
// tell a clean EOF from a truncated one.
func readSSE(ctx context.Context, scanner *bufio.Scanner, out chan<- sseFrame, errc chan<- error) {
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
	if err := scanner.Err(); err != nil {
		flush()
		select {
		case errc <- err:
		case <-ctx.Done():
		}
		return
	}
	flush()
}
