package endpoint

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

const testWav = "RIFFfake-wav-bytes"

func dataURI(media string, raw []byte) string {
	return "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(raw)
}

func TestEncodeMultipartIfDeclared(t *testing.T) {
	model := provider.ModelSpec{ID: "qwen3-asr", Kind: protocol.KindTranscription, Multipart: boolPtr(true)}
	ep := provider.Endpoint{Path: "/v1/audio/transcriptions"}

	body, _ := json.Marshal(map[string]any{
		"model":       "qwen3-asr",
		"language":    "zh",
		"temperature": "0",
		"file":        dataURI("audio/wav", []byte(testWav)),
	})
	out := &UpstreamRequest{Body: body, Headers: map[string]string{
		// A stale client boundary must be replaced.
		"Content-Type": "multipart/form-data; boundary=stale-client-boundary",
	}}
	if err := EncodeMultipartIfDeclared(out, model, ep); err != nil {
		t.Fatal(err)
	}
	ct := out.Headers["Content-Type"]
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		t.Fatalf("content type %q: %v", ct, err)
	}
	if mediaType != "multipart/form-data" {
		t.Fatalf("media type %q", mediaType)
	}
	if params["boundary"] == "" || params["boundary"] == "stale-client-boundary" {
		t.Fatalf("boundary not regenerated: %q", params["boundary"])
	}

	mr := multipart.NewReader(bytes.NewReader(out.Body), params["boundary"])
	fields := map[string]string{}
	var filePart []byte
	var fileType, fileName string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(part)
		name := part.FormName()
		if name == "file" {
			filePart = data
			fileType = part.Header.Get("Content-Type")
			fileName = part.FileName()
			continue
		}
		fields[name] = string(data)
	}
	if string(filePart) != testWav {
		t.Fatalf("file part %q, want %q", filePart, testWav)
	}
	if fileType != "audio/wav" {
		t.Fatalf("file content type %q", fileType)
	}
	if !strings.Contains(fileName, "file") {
		t.Fatalf("file part missing a filename: %q", fileName)
	}
	if fields["model"] != "qwen3-asr" || fields["language"] != "zh" || fields["temperature"] != "0" {
		t.Fatalf("scalar fields %v", fields)
	}
}

func TestEncodeMultipartNoOpWhenNotDeclared(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"model": "m", "input": "hi"})
	out := &UpstreamRequest{Body: body, Headers: map[string]string{"Content-Type": "application/json"}}
	model := provider.ModelSpec{ID: "m", Kind: protocol.KindTranscription}
	if err := EncodeMultipartIfDeclared(out, model, provider.Endpoint{Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if string(out.Body) != string(body) || out.Headers["Content-Type"] != "application/json" {
		t.Fatalf("body or content type changed: %s %v", out.Body, out.Headers)
	}
}

func TestEncodeMultipartEndpointOverride(t *testing.T) {
	// Endpoint-level multipart overrides the model-level default.
	model := provider.ModelSpec{ID: "m", Kind: protocol.KindTranscription, Multipart: boolPtr(false)}
	ep := provider.Endpoint{Path: "/x", Multipart: boolPtr(true)}
	body := []byte(`{"model":"m","file":"` + dataURI("audio/mpeg", []byte("ID3")) + `"}`)
	out := &UpstreamRequest{Body: body, Headers: map[string]string{}}
	if err := EncodeMultipartIfDeclared(out, model, ep); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Headers["Content-Type"], "multipart/form-data; boundary=") {
		t.Fatalf("endpoint-level multipart was not honoured: %v", out.Headers)
	}
}

func TestSplitDataURI(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		mime string
		body string
	}{
		{"data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte("ab")), true, "audio/wav", "ab"},
		{"data:audio/mpeg;base64,AAAA", true, "audio/mpeg", "\x00\x00\x00"},
		{"data:audio/wav,plain", false, "", ""},
		{"https://cdn/a.wav", false, "", ""},
		{"data:;base64,AAAA", false, "", ""},
		{"data:audio/wav;base64,!!!notbase64", false, "", ""},
	}
	for _, c := range cases {
		media, raw, ok := splitDataURI(c.in)
		if ok != c.ok {
			t.Fatalf("%q: ok=%v, want %v", c.in, ok, c.ok)
		}
		if ok && (media != c.mime || string(raw) != c.body) {
			t.Fatalf("%q: got (%q,%q), want (%q,%q)", c.in, media, raw, c.mime, c.body)
		}
	}
}

func boolPtr(b bool) *bool { return &b }
