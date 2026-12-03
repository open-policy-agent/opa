// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build !opa_managed

package versioncheck

import (
	"fmt"
	"os"
	"strconv"
)

const VersionCheckFlagsEnabled = true

func Enabled() (bool, error) {
	enabledStr := os.Getenv("OPA_VERSION_CHECK_ENABLED")
	if enabledStr == "" {
		return true, nil
	}

	enabled, err := strconv.ParseBool(enabledStr)
	if err != nil {
		return false, fmt.Errorf("invalid value %q of OPA_VERSION_CHECK_ENABLED environment variable: must be a boolean", enabledStr)
	}

	return enabled, nil
}
