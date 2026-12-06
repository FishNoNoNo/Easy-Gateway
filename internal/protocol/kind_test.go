package protocol

import "testing"

func TestKindValid(t *testing.T) {
	for _, k := range []Kind{KindChat, KindEmbedding, KindVideo, KindRaw} {
		if !k.Valid() {
			t.Fatalf("%s should be valid", k)
		}
	}
	if Kind("nope").Valid() {
		t.Fatal("unknown kind must be invalid")
	}
}

func TestCanonicalRequestBodyParsesOnce(t *testing.T) {
	r := &CanonicalRequest{}
	r.SetRawBody([]byte(`{"model":"x","n":1}`))
	b1, err := r.Body()
	if err != nil {
		t.Fatal(err)
	}
	if b1["model"] != "x" {
		t.Fatalf("unexpected body: %#v", b1)
	}
	b2, _ := r.Body()
	if &b1 == &b2 {
		t.Fatal("expected stable map")
	}
	if b1["model"] != b2["model"] {
		t.Fatal("cached parse changed")
	}
	r.SetRawBody([]byte(`{"model":"y"}`))
	b3, _ := r.Body()
	if b3["model"] != "y" {
		t.Fatal("SetRawBody must reset the cached parse")
	}
}

func TestCanonicalRequestBodyInvalidJSON(t *testing.T) {
	r := &CanonicalRequest{}
	r.SetRawBody([]byte(`{not json`))
	if _, err := r.Body(); err == nil {
		t.Fatal("expected error for invalid json")
	}
}

func TestErrorClassRetriable(t *testing.T) {
	cases := map[ErrorClass]bool{
		ClassNetwork: true, ClassTimeout: true, ClassRate: true,
		ClassOverload: true, ClassAdapter: true,
		ClassInvalidRequest: false, ClassAuth: false, ClassModelNotFound: false,
		ClassCapability: false, ClassContent: false,
	}
	for c, want := range cases {
		if got := c.Retriable(); got != want {
			t.Errorf("%s retriable=%v want %v", c, got, want)
		}
	}
}

func TestAsGatewayWrapsUnknown(t *testing.T) {
	e := AsGateway(errString("boom"), "internal")
	if e.Class != ClassAdapter || e.Code != "internal" {
		t.Fatalf("unexpected: %#v", e)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestJobStatusTerminal(t *testing.T) {
	if !JobCompleted.Terminal() || JobQueued.Terminal() {
		t.Fatal("terminal classification wrong")
	}
}
