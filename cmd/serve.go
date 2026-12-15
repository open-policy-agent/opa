// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package cmd

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/open-policy-agent/opa/cmd/internal/env"
	"github.com/open-policy-agent/opa/internal/versioncheck"
	"github.com/open-policy-agent/opa/v1/runtime"
)

// serveFeatures are the features that 'serve' turns off unless enabled with a
// flag. There is deliberately no way to enable them from the configuration
// file, so a configuration pushed through discovery cannot turn them on.
type serveFeatures struct {
	policyAPI      bool
	dataWriteAPI   bool
	queryAPI       bool
	partialEvalAPI bool
	configAPI      bool
	statusAPI      bool
	debugParams    bool
	versionCheck   bool
}

func (f *serveFeatures) addFlags(fs *pflag.FlagSet) {
	fs.BoolVar(&f.policyAPI, "enable-policy-api", false, "enable the Policy API (/v1/policies)")
	fs.BoolVar(&f.dataWriteAPI, "enable-data-write-api", false, "enable writes (PUT, PATCH and DELETE) through the Data API (/v1/data)")
	fs.BoolVar(&f.queryAPI, "enable-query-api", false, "enable ad-hoc queries through the Query API (/v1/query)")
	fs.BoolVar(&f.partialEvalAPI, "enable-partial-eval-api", false, "enable partial evaluation of ad-hoc queries through POST /v1/compile")
	fs.BoolVar(&f.configAPI, "enable-config-api", false, "enable the Config API (/v1/config)")
	fs.BoolVar(&f.statusAPI, "enable-status-api", false, "enable the Status API (/v1/status)")
	fs.BoolVar(&f.debugParams, "enable-debug-params", false, "enable the explain, instrument, metrics and provenance query parameters")
	fs.BoolVar(&f.versionCheck, "enable-version-check", false, "enable the version check against GitHub releases (see: https://www.openpolicyagent.org/docs/privacy)")
	if versioncheck.Managed {
		if err := fs.MarkHidden("enable-version-check"); err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
	}
}

// versionCheckFeatureHelp lists --enable-version-check among the features
// 'serve' turns off, except in managed builds, which hide the flag.
func versionCheckFeatureHelp() string {
	if versioncheck.Managed {
		return ""
	}
	return "    --enable-version-check     the version check against GitHub releases\n"
}

func initServe(root *cobra.Command, brand string) {
	serve := root.Name() + " serve"
	cmdParams := newRunParams()
	var features serveFeatures

	serveCommand := &cobra.Command{
		Use:   "serve",
		Short: `Start ` + brand + ` as a locked-down server (experimental)`,
		Long: `Start an instance of ` + brand + ` as a server.

    $ ` + serve + `

` + experimentalHelp(root.Name()+" run --server") + `The 'serve' command starts the ` + brand + ` runtime as a server that exposes an HTTP
API for policy decisions. Unlike '` + root.Name() + ` run --server', it turns off
features with security implications unless they are enabled with a flag:

    --enable-policy-api        the Policy API (/v1/policies)
    --enable-data-write-api    writes (PUT, PATCH and DELETE) through the Data API
    --enable-query-api         ad-hoc queries through the Query API (/v1/query)
    --enable-partial-eval-api  partial evaluation of ad-hoc queries through POST /v1/compile
    --enable-config-api        the Config API (/v1/config)
    --enable-status-api        the Status API (/v1/status)
    --enable-debug-params      the explain, instrument, metrics and provenance query parameters
` + versionCheckFeatureHelp() + `
These features can only be enabled on the command line, so a configuration file or
a discovery bundle cannot turn them on. The /metrics endpoint is only served on the
--diagnostic-addr listeners, the page with version and build information on GET /
is turned off, and --v0-compatible does not change the default listening address.

` + loadingHelp(brand) + pathsHelp(serve) + remoteBundleHelp(serve) +
			verificationHelp(brand, "serve", serve) + watchHelp() + watchConfigHelp("") +
			knownSchemaHelp() + v0CompatibleHelp(false) + cipherSuitesHelp(),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return env.CmdFlags.CheckEnvironmentVariables(cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true

			ctx := cmd.Context()
			rt, err := initServeRuntime(ctx, cmdParams, features, args)
			if err != nil {
				fmt.Println("error:", err)
				return err
			}
			return rt.Serve(ctx)
		},
	}

	fs := serveCommand.Flags()
	addRuntimeFlags(fs, &cmdParams)
	addServerFlags(fs, &cmdParams, brand)
	features.addFlags(fs)

	serveCommand.SetUsageTemplate(runtimeUsageTemplate)
	root.AddCommand(serveCommand)
}

func initServeRuntime(ctx context.Context, params runCmdParams, f serveFeatures, args []string) (*runtime.Runtime, error) {
	params.rt.DisablePolicyAPI = !f.policyAPI
	params.rt.DisableDataWriteAPI = !f.dataWriteAPI
	params.rt.DisableQueryAPI = !f.queryAPI
	params.rt.DisablePartialEvalAPI = !f.partialEvalAPI
	params.rt.DisableConfigAPI = !f.configAPI
	params.rt.DisableStatusAPI = !f.statusAPI
	params.rt.DisableIndexPage = true
	params.rt.DisableDebugParams = !f.debugParams
	params.rt.DisableMainMetrics = true
	params.skipVersionCheck = !f.versionCheck

	// 'serve' never moves the default address to every interface, not even with
	// --v0-compatible, so the address is treated as chosen by the user.
	return initRuntime(ctx, params, args, true)
}
