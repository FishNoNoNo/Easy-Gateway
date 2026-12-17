package endpoint

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/textproto"
	"sort"
	"strings"
)

// encodeMultipart serialises a canonical JSON object as multipart/form-data.
// It is the outbound mirror of the ingress decoder: a string value holding a
// data URI (data:<mime>;base64,<data>) becomes a file part, every other value
// becomes a plain form field. The generated Content-Type (with its boundary)
// is returned so the caller can pin it on the request, overriding any
// multipart Content-Type forwarded from the client.
func encodeMultipart(doc map[string]any) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		v := doc[k]
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if media, data, isFile := splitDataURI(s); isFile {
				ext := ""
				if exts, _ := mime.ExtensionsByType(media); len(exts) > 0 {
					ext = exts[0]
				}
				hdr := make(textproto.MIMEHeader)
				hdr.Set("Content-Disposition",
					fmt.Sprintf(`form-data; name=%q; filename=%q`, k, k+ext))
				hdr.Set("Content-Type", media)
				part, err := mw.CreatePart(hdr)
				if err != nil {
					return nil, "", err
				}
				if _, err := part.Write(data); err != nil {
					return nil, "", err
				}
				continue
			}
		}
		if err := mw.WriteField(k, multipartFieldValue(v)); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// splitDataURI parses "data:<mime>;base64,<data>". A non-base64 or malformed
// value is not a file and stays a plain field.
func splitDataURI(s string) (string, []byte, bool) {
	if !strings.HasPrefix(s, "data:") {
		return "", nil, false
	}
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return "", nil, false
	}
	head := s[len("data:"):comma]
	// The RFC 2397 form is "data:<mediatype>[;base64],<data>". The bare
	// ";base64" marker has no parameter value, which mime.ParseMediaType
	// rejects, so split the media type off by hand.
	mediaType := head
	lower := strings.ToLower(head)
	isBase64 := false
	if i := strings.IndexByte(lower, ';'); i >= 0 {
		for _, param := range strings.Split(lower[i+1:], ";") {
			if strings.TrimSpace(param) == "base64" {
				isBase64 = true
			}
		}
		mediaType = head[:i]
	}
	mediaType = strings.TrimSpace(mediaType)
	if !isBase64 || !strings.Contains(mediaType, "/") {
		return "", nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(s[comma+1:])
	if err != nil {
		return "", nil, false
	}
	return mediaType, raw, true
}

func multipartFieldValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool, float64, int, int64:
		return fmt.Sprint(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}
