package ingress

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/textproto"
	"testing"
)

func multipartBody(t *testing.T, fileField, filename, fileType string, fileData []byte, fields map[string]string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if fileField != "" {
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition",
			`form-data; name="`+fileField+`"; filename="`+filename+`"`)
		hdr.Set("Content-Type", fileType)
		part, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(fileData)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return mw.FormDataContentType(), buf.Bytes()
}

func TestDecodeMultipartBodyFieldsAndFile(t *testing.T) {
	ct, body := multipartBody(t, "file", "clip.wav", "audio/wav", []byte("RIFFfake-wav"),
		map[string]string{"model": "qwen3-asr", "language": "zh", "response_format": "json"})
	out, err := decodeMultipartBody(ct, body)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "qwen3-asr" || doc["language"] != "zh" || doc["response_format"] != "json" {
		t.Fatalf("scalar fields: %v", doc)
	}
	wantFile := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte("RIFFfake-wav"))
	if doc["file"] != wantFile {
		t.Fatalf("file field %q, want %q", doc["file"], wantFile)
	}
}

func TestDecodeMultipartBodyGuessesTypeFromFilename(t *testing.T) {
	ct, body := multipartBody(t, "file", "clip.mp3", "application/octet-stream", []byte("ID3"),
		map[string]string{"model": "m"})
	out, err := decodeMultipartBody(ct, body)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	file, _ := doc["file"].(string)
	if len(file) < len("data:audio/mpeg;base64,") || file[:len("data:audio/mpeg;base64,")] != "data:audio/mpeg;base64," {
		t.Fatalf("filename extension not used to guess the media type: %q", file)
	}
}

func TestDecodeMultipartBodyNoFileStillJSON(t *testing.T) {
	ct, body := multipartBody(t, "", "", "", nil, map[string]string{"model": "m", "input": "hi"})
	out, err := decodeMultipartBody(ct, body)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	if doc["model"] != "m" || doc["input"] != "hi" {
		t.Fatalf("doc %v", doc)
	}
}

func TestDecodeMultipartBodyRejectsNonMultipart(t *testing.T) {
	if _, err := decodeMultipartBody("application/json", []byte(`{}`)); err == nil {
		t.Fatal("a non-multipart content type must be refused")
	}
	if _, err := decodeMultipartBody("multipart/form-data", []byte("x")); err == nil {
		t.Fatal("a multipart body without a boundary must be refused")
	}
}
