package provider

import (
	"encoding/json"
	"testing"
)

func TestCapabilitiesJSONTags(t *testing.T) {
	b, err := json.Marshal(Capabilities{StartSession: true, PermissionsDurable: true, QueuedPrompts: true})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"start_session":true,"always_reply":false,"permissions_durable":true,"transcripts":false,"queued_prompts":true,"usage":false}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}
