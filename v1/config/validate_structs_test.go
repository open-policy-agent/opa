// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package config_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/config"
	"github.com/open-policy-agent/opa/v1/keys"
	"github.com/open-policy-agent/opa/v1/plugins/bundle"
	"github.com/open-policy-agent/opa/v1/plugins/discovery"
	"github.com/open-policy-agent/opa/v1/plugins/logs"
	"github.com/open-policy-agent/opa/v1/plugins/rest"
	"github.com/open-policy-agent/opa/v1/plugins/status"
	"github.com/open-policy-agent/opa/v1/topdown/cache"
)

// TestCoreSpecsRecognizeStructFields guards against validate.rego falling
// behind the Go types that decode each config section: every JSON field of
// those types must be accepted without an "unknown configuration option"
// warning. Sections whose specs are derived from structs at init time (e.g.
// server.metrics) can't drift and aren't covered here.
func TestCoreSpecsRecognizeStructFields(t *testing.T) {
	var specs []config.ConfigSpec
	specs = append(specs, config.SpecsFromStruct[logs.Config]("decision_logs")...)
	specs = append(specs, config.SpecsFromStruct[status.Config]("status")...)
	specs = append(specs, config.SpecsFromStruct[discovery.Config]("discovery")...)
	specs = append(specs, config.SpecsFromStruct[bundle.Source]("bundles", "*")...)
	specs = append(specs, config.ConfigSpec{Pattern: []string{"services", "*"}, Keys: topLevelJSONKeys[rest.Config]()})
	specs = append(specs, config.SpecsFromStruct[keys.Config]("keys", "*")...)
	specs = append(specs, config.SpecsFromStruct[cache.Config]("caching")...)

	// The deprecated single-bundle config. Its untagged Bundles field is decoded
	// from "bundles" instead, so drop it and the specs derived from it.
	for _, s := range config.SpecsFromStruct[bundle.Config]("bundle") {
		if len(s.Pattern) > 1 && s.Pattern[1] == "Bundles" {
			continue
		}
		s.Keys = slices.DeleteFunc(s.Keys, func(k string) bool { return k == "Bundles" })
		specs = append(specs, s)
	}

	for _, spec := range specs {
		t.Run(specName(spec), func(t *testing.T) {
			assertNoUnknownOptions(t, spec)
		})
	}
}

// topLevelJSONKeys returns T's own JSON field names without descending into
// nested types, for types like rest.Config whose auth plugin fields are too
// deep for config.SpecsFromStruct.
func topLevelJSONKeys[T any]() []string {
	var names []string
	for f := range reflect.TypeFor[T]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.IsExported() && name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}

func specName(spec config.ConfigSpec) string {
	return strings.Join(append([]string{"root"}, spec.Pattern...), ".")
}

func assertNoUnknownOptions(t *testing.T, spec config.ConfigSpec) {
	t.Helper()

	// Build a config with every key of the spec set at the spec's path.
	section := map[string]any{}
	for _, k := range spec.Keys {
		section[k] = true
	}
	var cfg any = section
	for _, seg := range slices.Backward(spec.Pattern) {
		if seg == "*" {
			seg = "x"
		}
		cfg = map[string]any{seg: cfg}
	}

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := config.ParseConfig(raw, "id")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(conf.Warnings) != 0 {
		t.Errorf("fields of the Go type are missing from validate.rego: %v", conf.Warnings)
	}
}
