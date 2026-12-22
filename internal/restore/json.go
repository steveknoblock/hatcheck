package restore

import (
	"encoding/json"

	"github.com/steveknoblock/hatcheck/internal/metadata"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func mustNamePayload(label, hash string) json.RawMessage {
	b, _ := json.Marshal(metadata.NamePayload{Label: label, Hash: hash})
	return b
}
