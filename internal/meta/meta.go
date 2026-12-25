// Package meta is the bsb container metadata that travels inside the
// bsb.meta podman label as a single JSON document: the working project
// dir, user-passed mounts, package attrs, interactive shell, and revision
// digest.
// The flat labels (app=bsb, box=<name>) stay separate: podman label
// filters cannot see inside JSON, so filtering keeps working on them.
package meta

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// Label is the podman label key carrying the JSON payload.
const Label = "bsb.meta"

// Version is the meta schema version written at up and required by
// Decode; bump it when the payload shape changes incompatibly.
const Version = 1

// Mount is one user-passed bind with its mode.
type Mount struct {
	Src  string `json:"src"`
	Mode string `json:"mode"` // "rw" or "ro"
}

// Meta is the JSON payload of the bsb.meta label.
type Meta struct {
	Version  int      `json:"v"`
	Project  string   `json:"project"`
	Mounts   []Mount  `json:"mounts"`
	Packages []string `json:"packages,omitempty"`
	Revision string   `json:"revision,omitempty"`
	Shell    string   `json:"shell,omitempty"`
}

// Encode serializes m as the compact single-line label value.
func Encode(m Meta) (string, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("encode meta: %w", err)
	}
	return string(data), nil
}

// Decode parses a label value, rejecting unknown schema versions, missing
// projects and anything that is not a meta document (e.g. podman's
// "<no value>" for a missing label).
func Decode(s string) (Meta, error) {
	var m Meta
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return Meta{}, fmt.Errorf("decode meta: %w", err)
	}
	if m.Version != Version {
		return Meta{}, fmt.Errorf("decode meta: unsupported version %d (want %d)", m.Version, Version)
	}
	if m.Project == "" {
		return Meta{}, fmt.Errorf("decode meta: missing project")
	}
	return m, nil
}

// Revision returns the full lowercase hex SHA256 digest of v's JSON encoding.
func Revision(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal revision: %w", err)
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}
