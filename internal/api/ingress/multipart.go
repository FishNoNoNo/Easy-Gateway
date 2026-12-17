package ingress

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"path/filepath"
	"strings"
)

// decodeMultipartBody converts a client multipart/form-data request (the shape
// OpenAI audio transcription/translation clients send) into the canonical JSON
// body. Scalar fields stay strings; file parts become data URIs
// (data:<mime>;base64,<data>) under their field name, so a JSON-speaking
// upstream adapter can forward the audio without touching raw bytes and an
// OpenAI-compatible upstream can be re-encoded back to multipart.
func decodeMultipartBody(contentType string, body []byte) ([]byte, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		return nil, fmt.Errorf("not a multipart body")
	}
	boundary := params["boundary"]
	if boundary == "" {
		return nil, fmt.Errorf("multipart boundary missing")
	}

	out := map[string]any{}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for i := 0; ; i++ {
		if i > 1024 {
			return nil, fmt.Errorf("too many multipart parts")
		}
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read multipart part: %w", err)
		}
		name := part.FormName()
		filename := part.FileName()
		partType := part.Header.Get("Content-Type")
		data, rerr := io.ReadAll(part)
		_ = part.Close()
		if rerr != nil {
			return nil, fmt.Errorf("read multipart field %s: %w", name, rerr)
		}
		if name == "" {
			continue
		}
		if filename != "" || isFileContentType(partType) {
			if partType == "" || strings.HasPrefix(strings.ToLower(partType), "application/octet-stream") {
				if guess := mime.TypeByExtension(filepath.Ext(filename)); guess != "" {
					partType = guess
				}
			}
			if partType == "" {
				partType = "application/octet-stream"
			}
			out[name] = "data:" + partType + ";base64," + base64.StdEncoding.EncodeToString(data)
			continue
		}
		val := string(data)
		if prev, exists := out[name]; exists {
			switch p := prev.(type) {
			case []string:
				out[name] = append(p, val)
			default:
				out[name] = []string{fmt.Sprint(prev), val}
			}
		} else {
			out[name] = val
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("multipart body has no fields")
	}
	return json.Marshal(out)
}

func isFileContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if ct == "" {
		return false
	}
	return !strings.HasPrefix(ct, "text/") && ct != "application/json" && !strings.HasPrefix(ct, "application/x-www-form-urlencoded")
}
