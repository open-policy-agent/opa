// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build opa_managed

package cmd

import "testing"

func TestCommandVersionCheckFlagsHidden(t *testing.T) {
	testCases := []struct {
		command, flag string
		hidden        bool
	}{
		{command: "run", flag: "skip-version-check", hidden: true},
		{command: "repl", flag: "skip-version-check", hidden: true},
		{command: "serve", flag: "enable-version-check", hidden: true},
		{command: "version", flag: "check", hidden: true},
	}

	rootCommand := Command(nil, "OPA")

	for _, tc := range testCases {
		t.Run(tc.command, func(t *testing.T) {
			c, _, err := rootCommand.Find([]string{tc.command})
			if err != nil {
				t.Fatal(err)
			}
			f := c.Flags().Lookup(tc.flag)
			if f == nil {
				t.Fatalf("Expected %s command to accept the --%s flag", tc.command, tc.flag)
			}
			if f.Hidden != tc.hidden {
				t.Errorf("Expected hidden to be %v for --%s of the %s command", tc.hidden, tc.flag, tc.command)
			}
		})
	}

	c, _, err := rootCommand.Find([]string{"version"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Flags().Parse([]string{"-c"}); err != nil {
		t.Fatalf("Expected the -c shorthand to be accepted: %v", err)
	}
}
