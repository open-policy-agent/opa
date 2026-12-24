// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package wasm

import (
	"encoding/binary"

	"github.com/open-policy-agent/opa/internal/wasm/module"
)

// The producers custom section is described by the WebAssembly tool
// conventions: https://github.com/WebAssembly/tool-conventions/blob/main/ProducersSection.md
// It records which tools produced or processed a module, so tools such as
// wasm-tools and wasm-objdump can show where a module came from without
// anyone needing to know a tool specific section name.
const producersSectionName = "producers"

// processedByField is the producers field that names the tools that
// transformed the module, as opposed to those that authored its sources.
const processedByField = "processed-by"

// setProducerVersion records name and version as the tool that produced the
// module, replacing any producers section the module already carries. An
// inherited section describes the module the Wasm code was compiled from
// rather than the one OPA emitted, so it is dropped rather than merged.
func setProducerVersion(sections []module.CustomSection, name, version string) []module.CustomSection {
	updated := make([]module.CustomSection, 0, len(sections)+1)
	for _, section := range sections {
		if section.Name != producersSectionName {
			updated = append(updated, section)
		}
	}
	return append(updated, module.CustomSection{
		Name: producersSectionName,
		Data: encodeProducers([]producerField{{
			name:   processedByField,
			values: []producerValue{{name: name, version: version}},
		}}),
	})
}

// producerField is one field of the producers section, such as "processed-by".
type producerField struct {
	name   string
	values []producerValue
}

// producerValue is one tool entry of a producers field.
type producerValue struct {
	name    string
	version string
}

// encodeProducers encodes fields as the contents of a producers custom section.
func encodeProducers(fields []producerField) []byte {
	var buf []byte
	buf = binary.AppendUvarint(buf, uint64(len(fields)))
	for _, field := range fields {
		buf = appendName(buf, field.name)
		buf = binary.AppendUvarint(buf, uint64(len(field.values)))
		for _, value := range field.values {
			buf = appendName(buf, value.name)
			buf = appendName(buf, value.version)
		}
	}
	return buf
}

func appendName(buf []byte, name string) []byte {
	buf = binary.AppendUvarint(buf, uint64(len(name)))
	return append(buf, name...)
}
