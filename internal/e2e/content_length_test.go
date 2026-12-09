package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// shapeAdapter rewrites the response body in beforeResponseClient, so the client body
// no longer matches the upstream Content-Length. It uses a kind that is not a
// task entry: this pins the engine's header handling, not the task path.
const shapeAdapter = `defineProvider({
  apiVersion: 1, id: 'sh', name: 'SH', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'sh-emb', kind: 'embedding',
    endpoints: [{ path: '/v1/embeddings' }],
    pricing: { currency: 'USD' }
  }],
  hooks: ['beforeResponseClient'],
  beforeResponseClient(ctx) {
    const r = ctx.response.json
    return { result: r.data.map(function (d) { return d.embedding }) }
  }
})`

// TestEndToEndShapedResponseDropsContentLength pins the fix for the browser's
// "failed to fetch": the upstream Content-Length describes the raw body, not
// the shaped one, so forwarding it truncates the response.
func TestEndToEndShapedResponseDropsContentLength(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1796808747,"data":[{"url":"https://getapib.org/f/image/7318279472260821-5ada6e5f-8172-4422-98c6-7b987559aef5-image_40PJAX4ZPMC5PVY67970JTS3C9_0.png"}]}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"sh": shapeAdapter}, up.URL)
	resp, body := h.post(t, "/v1/embeddings", `{"model":"sh-emb","input":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out struct {
		Result [][]float64 `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("parse %v (%s)", err, body)
	}
	if len(out.Result) != 1 {
		t.Fatalf("result %v, want one embedding", out.Result)
	}
	// The client must see a length matching what it actually received.
	if cl := resp.Header.Get("Content-Length"); cl != "" && cl != itoa(len(body)) {
		t.Fatalf("content-length %q but body is %d bytes", cl, len(body))
	}
	if resp.ContentLength >= 0 && resp.ContentLength != int64(len(body)) {
		t.Fatalf("declared %d bytes, read %d", resp.ContentLength, len(body))
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
