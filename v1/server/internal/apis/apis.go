// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package apis implements the server.apis configuration: per-API options, one
// sub-object per API. Each API's options and their semantics live in the API's
// own package; this package only maps the shared parent key.
package apis

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/open-policy-agent/opa/v1/config"
	"github.com/open-policy-agent/opa/v1/server/internal/policyapi"
)

func init() {
	config.RegisterConfigSpec(config.SpecsFromStruct[APIs]("server", "apis")...)
}

// APIs represents the server.apis configuration.
type APIs struct {
	Policy *policyapi.Config `json:"policy,omitempty"`
}

// Parse decodes the raw server.apis config. Empty input yields an empty APIs.
func Parse(raw []byte) (*APIs, error) {
	var a APIs
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("invalid server.apis config: %w", err)
		}
	}
	return &a, nil
}
