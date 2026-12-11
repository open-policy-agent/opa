// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package cmd

import (
	"testing"

	"github.com/spf13/pflag"
)

func TestREPLFlagsMatchRun(t *testing.T) {
	run, repl := subcommandFlags(t, "run"), subcommandFlags(t, "repl")

	server := pflag.NewFlagSet("server", pflag.ContinueOnError)
	p := newRunParams()
	addServerFlags(server, &p, "OPA")

	run.VisitAll(func(rf *pflag.Flag) {
		if rf.Name == "server" || server.Lookup(rf.Name) != nil {
			return
		}
		f := repl.Lookup(rf.Name)
		if f == nil {
			t.Errorf("--%s from run is missing on repl", rf.Name)
			return
		}
		if f.Shorthand != rf.Shorthand || f.DefValue != rf.DefValue || f.Usage != rf.Usage || f.Deprecated != rf.Deprecated {
			t.Errorf("--%s on repl differs from run's", rf.Name)
		}
	})

	server.VisitAll(func(f *pflag.Flag) {
		if repl.Lookup(f.Name) != nil {
			t.Errorf("repl should not have server flag --%s", f.Name)
		}
	})
	if repl.Lookup("server") != nil {
		t.Error("repl should not have --server")
	}
}

func subcommandFlags(t *testing.T, name string) *pflag.FlagSet {
	t.Helper()
	for _, c := range Command(nil, "OPA").Commands() {
		if c.Name() == name {
			return c.Flags()
		}
	}
	t.Fatalf("no %q command", name)
	return nil
}
