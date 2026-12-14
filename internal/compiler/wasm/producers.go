// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package wasm

import (
	"encoding/binary"
	"errors"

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

// setProducerVersion records name and version as a producer of the module.
// It updates the existing producers section when there is one, replacing an
// earlier entry for name, and appends the section otherwise.
func setProducerVersion(sections []module.CustomSection, name, version string) []module.CustomSection {
	for i := range sections {
		if sections[i].Name != producersSectionName {
			continue
		}
		fields, err := parseProducers(sections[i].Data)
		if err != nil {
			// Leave a section we cannot read alone rather than dropping what
			// another tool wrote into it.
			break
		}
		sections[i].Data = encodeProducers(setProducer(fields, name, version))
		return sections
	}
	return append(sections, module.CustomSection{
		Name: producersSectionName,
		Data: encodeProducers(setProducer(nil, name, version)),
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

// setProducer adds name/version to the processed-by field, replacing an entry
// for name if the field already has one.
func setProducer(fields []producerField, name, version string) []producerField {
	for i := range fields {
		if fields[i].name != processedByField {
			continue
		}
		for j := range fields[i].values {
			if fields[i].values[j].name == name {
				fields[i].values[j].version = version
				return fields
			}
		}
		fields[i].values = append(fields[i].values, producerValue{name: name, version: version})
		return fields
	}
	return append(fields, producerField{
		name:   processedByField,
		values: []producerValue{{name: name, version: version}},
	})
}

// parseProducers decodes the contents of a producers custom section.
func parseProducers(data []byte) ([]producerField, error) {
	fieldCount, n := binary.Uvarint(data)
	if n <= 0 {
		return nil, errors.New("producers: bad field count")
	}
	data = data[n:]

	fields := make([]producerField, 0, fieldCount)
	for i := uint64(0); i < fieldCount; i++ {
		var field producerField
		var err error
		if field.name, data, err = readName(data); err != nil {
			return nil, err
		}
		valueCount, n := binary.Uvarint(data)
		if n <= 0 {
			return nil, errors.New("producers: bad value count")
		}
		data = data[n:]

		for j := uint64(0); j < valueCount; j++ {
			var value producerValue
			if value.name, data, err = readName(data); err != nil {
				return nil, err
			}
			if value.version, data, err = readName(data); err != nil {
				return nil, err
			}
			field.values = append(field.values, value)
		}
		fields = append(fields, field)
	}
	return fields, nil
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

func readName(data []byte) (string, []byte, error) {
	length, n := binary.Uvarint(data)
	if n <= 0 || uint64(len(data[n:])) < length {
		return "", nil, errors.New("producers: bad name length")
	}
	return string(data[n : n+int(length)]), data[n+int(length):], nil
}

func appendName(buf []byte, name string) []byte {
	buf = binary.AppendUvarint(buf, uint64(len(name)))
	return append(buf, name...)
}
