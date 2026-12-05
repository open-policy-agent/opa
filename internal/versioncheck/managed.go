// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

//go:build opa_managed

package versioncheck

const VersionCheckFlagsEnabled = false

func Enabled() (bool, error) {
	return false, nil
}
