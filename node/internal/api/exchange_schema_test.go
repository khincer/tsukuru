package api

import (
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/schematest"
)

// the exchange operation is documented, public, and the only public operation
func TestExchangeDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	paths, _ := doc["paths"].(map[string]any)
	public := 0
	for p, item := range paths {
		for m, o := range item.(map[string]any) {
			op, _ := o.(map[string]any)
			if sec, ok := op["security"].([]any); ok && len(sec) == 0 {
				public++
				if p != "/api/v1/auth/exchange" || m != "post" {
					t.Errorf("%s %s is public; only POST /api/v1/auth/exchange may be", m, p)
				}
			}
		}
	}
	item, _ := paths["/api/v1/auth/exchange"].(map[string]any)
	op, _ := item["post"].(map[string]any)
	resp, _ := op["responses"].(map[string]any)
	if public != 1 || len(item) != 1 || op["operationId"] != "exchangeCode" {
		t.Fatalf("public ops = %d, exchange item = %v", public, item)
	}
	for _, code := range []string{"201", "400", "401", "403", "500"} {
		if resp[code] == nil {
			t.Errorf("exchange has no %s response", code)
		}
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	res, _ := schemas["ExchangeResult"].(map[string]any)
	req, _ := schemas["ExchangeRequest"].(map[string]any)
	if res["additionalProperties"] != false || len(res["required"].([]any)) != 3 || len(res["properties"].(map[string]any)) != 3 {
		t.Errorf("ExchangeResult = %v, want 3 required properties and additionalProperties false", res)
	}
	if req["additionalProperties"] != false || !slices.Equal(req["required"].([]any), []any{"code"}) {
		t.Errorf("ExchangeRequest = %v", req)
	}
	enum := schemas["Error"].(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
	if !slices.Contains(enum, any("invalid_code")) || !slices.Contains(enum, any("bad_request")) {
		t.Errorf("Error code enum = %v", enum)
	}
}

// a live exchange response validates; an extra field does not
func TestExchangeResponseValidates(t *testing.T) {
	e := newExRig(t)
	rec := e.valid("Laptop")
	if rec.Code != 201 {
		t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	if err := schematest.Valid(t, "ExchangeResult", rec.Body.Bytes()); err != nil {
		t.Fatalf("live response does not validate: %v", err)
	}
	extra := strings.Replace(rec.Body.String(), "{", `{"hash":"x",`, 1)
	if schematest.Valid(t, "ExchangeResult", []byte(extra)) == nil {
		t.Error("ExchangeResult accepted an extra field")
	}
	if err := schematest.Valid(t, "ExchangeRequest", []byte(`{"code":""}`)); err == nil {
		t.Error("ExchangeRequest accepted an empty code")
	}
}
