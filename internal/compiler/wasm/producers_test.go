// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package wasm

import (
	"bytes"
	"testing"

	"github.com/open-policy-agent/opa/internal/wasm/module"
)

func TestEncodeProducers(t *testing.T) {
	// One field, "processed-by", with the single value "opa" and version
	// "1.2.3": a count, length prefixed names, and a count of values.
	expected := []byte{
		0x01, // one field
		0x0c, 'p', 'r', 'o', 'c', 'e', 's', 's', 'e', 'd', '-', 'b', 'y',
		0x01, // one value
		0x03, 'o', 'p', 'a',
		0x05, '1', '.', '2', '.', '3',
	}
	got := encodeProducers([]producerField{{
		name:   processedByField,
		values: []producerValue{{name: "opa", version: "1.2.3"}},
	}})
	if !bytes.Equal(expected, got) {
		t.Fatalf("got % x, want % x", got, expected)
	}
}

func TestSetProducerVersionReplacesExistingSection(t *testing.T) {
	sections := []module.CustomSection{
		{Name: "other", Data: []byte("untouched")},
		{Name: producersSectionName, Data: []byte{0x00}},
	}

	got := setProducerVersion(sections, "opa", "1.2.3")

	if len(got) != 2 {
		t.Fatalf("expected 2 sections, got %d: %v", len(got), got)
	}
	if got[0].Name != "other" || string(got[0].Data) != "untouched" {
		t.Error("expected other custom sections to be left alone")
	}
	if got[1].Name != producersSectionName {
		t.Fatalf("expected the last section to be producers, got %q", got[1].Name)
	}
	expected := encodeProducers([]producerField{{
		name:   processedByField,
		values: []producerValue{{name: "opa", version: "1.2.3"}},
	}})
	if !bytes.Equal(expected, got[1].Data) {
		t.Errorf("got % x, want % x", got[1].Data, expected)
	}
}

func TestSetProducerVersionAddsSection(t *testing.T) {
	got := setProducerVersion(nil, "opa", "1.2.3")
	if len(got) != 1 || got[0].Name != producersSectionName {
		t.Fatalf("expected one producers section, got %v", got)
	}
}
