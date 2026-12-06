package secure

import "testing"

func TestBoxRoundTrip(t *testing.T) {
	b, err := NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := b.EncryptString("sk-secret")
	if err != nil {
		t.Fatal(err)
	}
	if string(enc) == "sk-secret" {
		t.Fatal("not encrypted")
	}
	got, err := b.DecryptString(enc)
	if err != nil {
		t.Fatal(err)
	}
	if got != "sk-secret" {
		t.Fatalf("got %q", got)
	}
}

func TestBoxRejectsShortKey(t *testing.T) {
	if _, err := NewBox(make([]byte, 16)); err == nil {
		t.Fatal("expected error")
	}
}

func TestMintGatewayKey(t *testing.T) {
	k, err := MintGatewayKey("pepper")
	if err != nil {
		t.Fatal(err)
	}
	if k.Hash != HashGatewayKey("pepper", k.Plaintext) {
		t.Fatal("hash mismatch")
	}
	if k.Hash == HashGatewayKey("other", k.Plaintext) {
		t.Fatal("pepper not applied")
	}
	if len(k.Prefix) != 12 {
		t.Fatalf("prefix %q", k.Prefix)
	}
}

func TestSplitBearer(t *testing.T) {
	if v, ok := SplitBearer("Bearer abc"); !ok || v != "abc" {
		t.Fatal("bearer parse")
	}
	if _, ok := SplitBearer("Basic abc"); ok {
		t.Fatal("basic must not parse")
	}
}
