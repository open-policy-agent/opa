// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package cmd

import (
	"slices"
	"testing"

	"github.com/spf13/pflag"

	"github.com/open-policy-agent/opa/internal/versioncheck"
)

func TestServeFeatures(t *testing.T) {
	t.Setenv("OPA_VERSION_CHECK_ENABLED", "")

	for _, tc := range []struct {
		args                                                                                        []string
		policyAPI, dataWriteAPI, queryAPI, partialEvalAPI, configAPI, statusAPI, debugParams, check bool
	}{
		{args: nil},
		{args: []string{"--enable-policy-api"}, policyAPI: true},
		{args: []string{"--enable-data-write-api"}, dataWriteAPI: true},
		{args: []string{"--enable-query-api"}, queryAPI: true},
		{args: []string{"--enable-partial-eval-api"}, partialEvalAPI: true},
		{args: []string{"--enable-config-api"}, configAPI: true},
		{args: []string{"--enable-status-api"}, statusAPI: true},
		{args: []string{"--enable-debug-params"}, debugParams: true},
		{args: []string{"--enable-version-check"}, check: !versioncheck.Managed},
	} {
		var f serveFeatures
		fs := pflag.NewFlagSet("serve", pflag.ContinueOnError)
		f.addFlags(fs)
		if err := fs.Parse(tc.args); err != nil {
			t.Fatal(err)
		}

		params := newTestRunParams()
		params.rt.V0Compatible = true
		rt, err := initServeRuntime(t.Context(), params, f, nil)
		if err != nil {
			t.Fatal(err)
		}

		p := rt.Params
		got := []bool{!p.DisablePolicyAPI, !p.DisableDataWriteAPI, !p.DisableQueryAPI, !p.DisablePartialEvalAPI, !p.DisableConfigAPI, !p.DisableStatusAPI, !p.DisableDebugParams, p.EnableVersionCheck}
		want := []bool{tc.policyAPI, tc.dataWriteAPI, tc.queryAPI, tc.partialEvalAPI, tc.configAPI, tc.statusAPI, tc.debugParams, tc.check}
		if !slices.Equal(got, want) {
			t.Errorf("%v: got enabled %v, want %v", tc.args, got, want)
		}
		if !p.DisableMainMetrics {
			t.Errorf("%v: expected /metrics to be off on the main listeners", tc.args)
		}
		if !p.DisableIndexPage {
			t.Errorf("%v: expected the index page to be off", tc.args)
		}
		if addrs := *p.Addrs; !slices.Equal(addrs, []string{"localhost:0"}) {
			t.Errorf("%v: expected --v0-compatible to keep the address, got %v", tc.args, addrs)
		}
	}
}

func TestServeFlagsMatchRun(t *testing.T) {
	run, serve := subcommandFlags(t, "run"), subcommandFlags(t, "serve")

	notServe := pflag.NewFlagSet("not-serve", pflag.ContinueOnError)
	p := newRunParams()
	addREPLFlags(notServe, &p, "OPA")
	addSkipVersionCheckFlags(notServe, &p)

	run.VisitAll(func(rf *pflag.Flag) {
		if rf.Name == "server" || notServe.Lookup(rf.Name) != nil {
			return
		}
		f := serve.Lookup(rf.Name)
		if f == nil {
			t.Errorf("--%s from run is missing on serve", rf.Name)
			return
		}
		if f.Shorthand != rf.Shorthand || f.DefValue != rf.DefValue || f.Usage != rf.Usage || f.Deprecated != rf.Deprecated {
			t.Errorf("--%s on serve differs from run's", rf.Name)
		}
	})

	notServe.VisitAll(func(f *pflag.Flag) {
		if serve.Lookup(f.Name) != nil {
			t.Errorf("serve should not have --%s", f.Name)
		}
	})
	if serve.Lookup("server") != nil {
		t.Error("serve should not have --server")
	}
}
