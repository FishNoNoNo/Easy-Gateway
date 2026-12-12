package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestJSONColumnsMarshalAsDocument is the core guarantee of the JSON columns:
// they are json.RawMessage, so serialising a model yields the document, never
// base64.
func TestJSONColumnsMarshalAsDocument(t *testing.T) {
	rec := &store.Request{
		ID: 7, PublicModel: "chat-x", Kind: "chat", Status: "success",
		PriceSnapshot: json.RawMessage(`{"pricing":{"input":3},"currency":"USD"}`),
		Units:         json.RawMessage(`{"pages":3}`),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var snap map[string]any
	if err := json.Unmarshal(got["price_snapshot"], &snap); err != nil {
		t.Fatalf("price_snapshot is not an object: %s (%v)", got["price_snapshot"], err)
	}
	if snap["currency"] != "USD" {
		t.Fatalf("price_snapshot content lost: %v", snap)
	}
	if !strings.Contains(string(got["units_json"]), "pages") {
		t.Fatalf("units_json not preserved: %s", got["units_json"])
	}
}

// TestRequestListViewOmitsHeavyColumns guards the list projection: a table row
// must not carry the price snapshot or the recorded upstream body.
func TestRequestListViewOmitsHeavyColumns(t *testing.T) {
	rec := &store.Request{
		ID: 1, PublicModel: "m", Status: "error",
		PriceSnapshot: json.RawMessage(`{"a":1}`), Units: json.RawMessage(`{"b":2}`),
		ErrorBody: `<html>502</html>`,
	}
	rowJSON, err := json.Marshal(newRequestRow(rec))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rowJSON), "price_snapshot") || strings.Contains(string(rowJSON), "units_json") {
		t.Fatalf("list row must not carry heavy JSON columns: %s", rowJSON)
	}
	if strings.Contains(string(rowJSON), "error_body") {
		t.Fatalf("list row must not carry the upstream body: %s", rowJSON)
	}
}

// TestPluginViewDecodesModels covers the plugins endpoint projection, which
// adds provider_count to the stored adapter.
func TestPluginViewDecodesModels(t *testing.T) {
	pl := &store.Plugin{
		ID: "p", Name: "P", ModelCount: 1,
		ModelsJSON: json.RawMessage(`[{"id":"m","kind":"chat"}]`),
	}
	b, err := json.Marshal(newPluginView(pl, 2))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var models []map[string]any
	if err := json.Unmarshal(got["models_json"], &models); err != nil {
		t.Fatalf("models_json is not an array: %s (%v)", got["models_json"], err)
	}
	if len(models) != 1 || models[0]["id"] != "m" {
		t.Fatalf("models_json content lost: %v", models)
	}
	if string(got["provider_count"]) != "2" {
		t.Fatalf("provider_count lost: %s", got["provider_count"])
	}
}
