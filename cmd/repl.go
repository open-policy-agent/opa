// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/open-policy-agent/opa/cmd/internal/env"
)

func initREPL(root *cobra.Command, brand string) {
	repl := root.Name() + " repl"
	cmdParams := newRunParams()

	// The plugins still stop gracefully when the shell exits. Match the period
	// 'run' uses, which comes from its --shutdown-grace-period default.
	cmdParams.rt.GracefulShutdownPeriod = defaultShutdownGracePeriod

	replCommand := &cobra.Command{
		Use:   "repl",
		Short: `Start ` + brand + ` in interactive mode (experimental)`,
		Long: `Start an instance of ` + brand + ` as an interactive shell.

    $ ` + repl + `

` + experimentalHelp(root.Name()+" run") + `The 'repl' command starts the ` + brand + ` runtime as an interactive shell (a
read-eval-print loop) where users can define rules and evaluate expressions. It is
the same as '` + root.Name() + ` run' without --server.

` + loadingHelp(brand) + replInputHelp(repl) + pathsHelp(repl) + remoteBundleHelp(repl) +
			verificationHelp(brand, "repl", repl) + watchHelp() + v0CompatibleHelp(false),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return env.CmdFlags.CheckEnvironmentVariables(cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true

			ctx := cmd.Context()
			rt, err := initRuntime(ctx, cmdParams, args, false)
			if err != nil {
				fmt.Println("error:", err)
				return err
			}
			return rt.StartREPL(ctx)
		},
	}

	fs := replCommand.Flags()
	addRuntimeFlags(fs, &cmdParams)
	addREPLFlags(fs, &cmdParams, brand)
	addSkipVersionCheckFlags(fs, &cmdParams)

	replCommand.SetUsageTemplate(runtimeUsageTemplate)
	root.AddCommand(replCommand)
}
