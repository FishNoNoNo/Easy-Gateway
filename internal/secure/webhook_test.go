package secure

import "testing"

func TestHMACSignVerify(t *testing.T) {
	master := make([]byte, 32)
	h := NewHMAC(master)
	body := []byte(`{"status":"done"}`)

	hexSig := h.Sign("kling", "", body)
	if !h.Verify("kling", "", hexSig, body) {
		t.Fatal("hex signature rejected")
	}
	if h.Verify("kling", "", hexSig, []byte(`{"status":"failed"}`)) {
		t.Fatal("tampered body accepted")
	}
	if h.Verify("other", "", hexSig, body) {
		t.Fatal("signature accepted for another provider")
	}
	// Base64 is a distinct encoding; a hex signature must not pass as base64.
	b64 := h.Sign("kling", "base64", body)
	if !h.Verify("kling", "base64", b64, body) {
		t.Fatal("base64 signature rejected")
	}
	if h.Verify("kling", "base64", hexSig, body) {
		t.Fatal("hex signature accepted as base64")
	}
	if h.Verify("kling", "rot13", hexSig, body) {
		t.Fatal("unknown encoding must not pass")
	}
	if NewHMAC(make([]byte, 32)).Sign("kling", "", body) != hexSig {
		t.Fatal("signature is not deterministic")
	}
}
