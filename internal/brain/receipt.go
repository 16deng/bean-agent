package brain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const ReceiptSchemaVersion = 1

// ContextReceipt records what context was assembled for a runtime and how it
// was delivered. It never contains credentials or memory bodies, only lengths
// and 12-character short hashes.
type ContextReceipt struct {
	SchemaVersion  int                    `json:"schema_version"` // 1
	ProjectSlug    string                 `json:"project_slug"`
	Runtime        string                 `json:"runtime"`
	RuntimeVersion string                 `json:"runtime_version,omitempty"`
	Sources        []ContextReceiptSource `json:"sources"`
}

// ContextReceiptSource describes one injected/considered source.
type ContextReceiptSource struct {
	Kind     string `json:"kind"` // "repo_agents_md" | "brain_card"
	Name     string `json:"name"`
	Bytes    int    `json:"bytes"`
	SHA256   string `json:"sha256"`   // 12-char short hash
	Delivery string `json:"delivery"` // "inline" | "file" | "none"
	Load     string `json:"load"`     // "delivered" | "verified" | "unverified" | "not_delivered"
	Stale    bool   `json:"stale,omitempty"`
}

// ShortHash returns the 12-character hex SHA-256 prefix of data.
func ShortHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

// MarshalJSONIndent renders a receipt without secrets.
func (r ContextReceipt) MarshalIndent() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}
