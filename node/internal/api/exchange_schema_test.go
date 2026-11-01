package api

import (
	"encoding/json"
	"regexp"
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

// the device operations are documented with bearer security; Device has no hash
func TestDevicesDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	paths, _ := doc["paths"].(map[string]any)
	for _, c := range []struct {
		path, method, id string
		codes            []string
	}{
		{"/api/v1/auth/devices", "get", "listDevices", []string{"200", "401", "403", "500"}},
		{"/api/v1/auth/devices/{id}", "delete", "revokeDevice", []string{"204", "401", "403", "404", "500"}},
	} {
		item, _ := paths[c.path].(map[string]any)
		op, _ := item[c.method].(map[string]any)
		if op["operationId"] != c.id {
			t.Fatalf("%s %s: operationId = %v, want %s", c.method, c.path, op["operationId"], c.id)
		}
		if sec, _ := op["security"].([]any); len(sec) != 1 || sec[0].(map[string]any)["bearer"] == nil {
			t.Errorf("%s security = %v, want bearer", c.id, op["security"])
		}
		resp, _ := op["responses"].(map[string]any)
		for _, code := range c.codes {
			if resp[code] == nil {
				t.Errorf("%s has no %s response", c.id, code)
			}
		}
	}
	dev, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)["Device"].(map[string]any)
	props, _ := dev["properties"].(map[string]any)
	if dev["additionalProperties"] != false || len(dev["required"].([]any)) != 7 || len(props) != 7 || props["hash"] != nil {
		t.Errorf("Device = %v, want 7 required properties, no hash, additionalProperties false", dev)
	}
}

// the live list validates element by element; an extra field does not
func TestDevicesResponseValidates(t *testing.T) {
	e := newExRig(t)
	_, hdr := e.pair()
	b, _ := e.addCred("B")
	if _, err := e.st.RevokeCredential(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", devicesPath, "", hdr...)
	var rows []json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("list: %d %v %s", rec.Code, err, rec.Body)
	}
	for _, r := range rows {
		if err := schematest.Valid(t, "Device", r); err != nil {
			t.Fatalf("live device does not validate: %v\n%s", err, r)
		}
	}
	extra := strings.Replace(string(rows[0]), "{", `{"hash":"x",`, 1)
	if schematest.Valid(t, "Device", []byte(extra)) == nil {
		t.Error("Device accepted an extra field")
	}
}

// every documented /auth operation is routed once a Creds registry is present
func TestAuthPathsRouted(t *testing.T) {
	e := newExRig(t)
	_, hdr := e.pair()
	param := regexp.MustCompile(`\{[^}]+\}`)
	n := 0
	for p, item := range schematest.Doc(t)["paths"].(map[string]any) {
		if !strings.HasPrefix(p, "/api/v1/auth/") || p == "/api/v1/auth/exchange" {
			continue
		}
		for m := range item.(map[string]any) {
			n++
			rec := e.do(strings.ToUpper(m), param.ReplaceAllString(p, "x"), "", hdr...)
			if strings.Contains(rec.Body.String(), "no such route") || rec.Code == 405 {
				t.Errorf("%s %s is documented but not routed: %d %s", m, p, rec.Code, rec.Body)
			}
		}
	}
	if n != 5 { // devices list and revoke, push-token put and delete, pairing-code mint
		t.Errorf("checked %d auth operations, want 5", n)
	}
}
