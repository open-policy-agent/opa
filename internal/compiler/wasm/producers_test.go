// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package wasm

import (
	"reflect"
	"testing"

	"github.com/open-policy-agent/opa/internal/wasm/module"
)

func TestParseProducersRoundTrip(t *testing.T) {
	sections := []module.CustomSection{
		{Name: producersSectionName, Data: encodeProducers([]producerField{
			{name: "language", values: []producerValue{{name: "Rust", version: "1.76.0"}}},
			{name: processedByField, values: []producerValue{{name: "clang", version: "21.1.8"}}},
		})},
	}

	fields, err := parseProducers(sections[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	expected := []producerField{
		{name: "language", values: []producerValue{{name: "Rust", version: "1.76.0"}}},
		{name: processedByField, values: []producerValue{{name: "clang", version: "21.1.8"}}},
	}
	if !reflect.DeepEqual(expected, fields) {
		t.Fatalf("got %v, want %v", fields, expected)
	}
	if got := encodeProducers(fields); !reflect.DeepEqual(sections[0].Data, got) {
		t.Errorf("round trip changed the section: got %v, want %v", got, sections[0].Data)
	}
}

func TestSetProducerVersionKeepsOtherProducers(t *testing.T) {
	sections := []module.CustomSection{
		{Name: "other", Data: []byte("untouched")},
		{Name: producersSectionName, Data: encodeProducers([]producerField{
			{name: processedByField, values: []producerValue{{name: "clang", version: "21.1.8"}}},
		})},
	}

	got := setProducerVersion(sections, "opa", "1.2.3")

	fields, err := parseProducers(got[1].Data)
	if err != nil {
		t.Fatal(err)
	}
	expected := []producerField{
		{name: processedByField, values: []producerValue{
			{name: "clang", version: "21.1.8"},
			{name: "opa", version: "1.2.3"},
		}},
	}
	if !reflect.DeepEqual(expected, fields) {
		t.Fatalf("got %v, want %v", fields, expected)
	}
	if got[0].Name != "other" || string(got[0].Data) != "untouched" {
		t.Error("expected other custom sections to be left alone")
	}
	if len(got) != len(sections) {
		t.Errorf("expected %d sections, got %d", len(sections), len(got))
	}
}

func TestSetProducerVersionReplacesExistingEntry(t *testing.T) {
	sections := []module.CustomSection{
		{Name: producersSectionName, Data: encodeProducers([]producerField{
			{name: processedByField, values: []producerValue{{name: "opa", version: "0.1.0"}}},
		})},
	}

	got := setProducerVersion(sections, "opa", "1.2.3")

	fields, err := parseProducers(got[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	expected := []producerField{
		{name: processedByField, values: []producerValue{{name: "opa", version: "1.2.3"}}},
	}
	if !reflect.DeepEqual(expected, fields) {
		t.Fatalf("got %v, want %v", fields, expected)
	}
}

func TestSetProducerVersionAddsSection(t *testing.T) {
	got := setProducerVersion(nil, "opa", "1.2.3")
	if len(got) != 1 || got[0].Name != producersSectionName {
		t.Fatalf("expected one producers section, got %v", got)
	}
	fields, err := parseProducers(got[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	expected := []producerField{
		{name: processedByField, values: []producerValue{{name: "opa", version: "1.2.3"}}},
	}
	if !reflect.DeepEqual(expected, fields) {
		t.Fatalf("got %v, want %v", fields, expected)
	}
}
