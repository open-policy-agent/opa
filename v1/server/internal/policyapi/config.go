// Copyright 2026 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package policyapi implements the configuration of the Policy API
// (server.apis.policy) and the matcher deciding which packages the API may
// not touch. The parent key, server.apis, is handled by package apis.
package policyapi

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
)

// DefaultProtectedPackages is the protected set used when
// server.apis.policy.protected_packages is undefined or null.
var DefaultProtectedPackages = []string{"system"}

// Config represents the server.apis.policy configuration.
type Config struct {
	// ProtectedPackages are packages the Policy API must not create, read,
	// update or delete modules in. nil (undefined or null) selects
	// DefaultProtectedPackages; an empty list disables protection.
	ProtectedPackages *[]string `json:"protected_packages,omitempty"`
	// AllowedPackages are carve-outs from ProtectedPackages. They never
	// grant access on their own.
	AllowedPackages []string `json:"allowed_packages,omitempty"`
}

// Matcher validates the config and compiles it to a Matcher. A nil Config, as
// when server.apis.policy is absent, yields the default matcher.
func (c *Config) Matcher() (*Matcher, error) {
	var cfg Config
	if c != nil {
		cfg = *c
	}

	protected := DefaultProtectedPackages
	if cfg.ProtectedPackages != nil {
		protected = *cfg.ProtectedPackages
	}

	m := &Matcher{}
	var errs []error
	for _, e := range protected {
		p, err := parseEntry(e)
		if err != nil {
			errs = append(errs, fmt.Errorf("server.apis.policy.protected_packages: %w", err))
			continue
		}
		m.protected = append(m.protected, p)
	}
	for _, e := range cfg.AllowedPackages {
		p, err := parseEntry(e)
		if err != nil {
			errs = append(errs, fmt.Errorf("server.apis.policy.allowed_packages: %w", err))
			continue
		}
		m.allowed = append(m.allowed, p)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	m.protectedNames = slices.Clone(protected)
	m.allowedNames = slices.Clone(cfg.AllowedPackages)
	return m, nil
}

// parseEntry parses a package as written after the "package" keyword. The
// "data" root is not part of it: "data.example" is the package data.example,
// whose ref is data.data.example.
func parseEntry(s string) ([]string, error) {
	if s == "" {
		return nil, errors.New("entry must not be empty")
	}
	segs := strings.Split(s, ".")
	for _, seg := range segs {
		if seg == "" {
			return nil, fmt.Errorf("entry %q has an empty segment", s)
		}
		if !ast.IsVarCompatibleString(seg) {
			return nil, fmt.Errorf("entry %q has an invalid segment %q", s, seg)
		}
	}
	return segs, nil
}

// Matcher decides whether a package is protected.
type Matcher struct {
	protected [][]string // The parsed protected packages
	allowed   [][]string // The parsed allowed package carve-outs

	protectedNames []string // The protected packages, as configured
	allowedNames   []string // The allowed package carve-outs, as configured
}

// NewDefaultMatcher returns the matcher used when nothing is configured.
func NewDefaultMatcher() *Matcher {
	m, _ := (*Config)(nil).Matcher() // the defaults are valid
	return m
}

// Protected reports whether the package at path (without the leading "data")
// is protected. The longest matching segment-prefix entry across protected and
// allowed packages wins; a tie goes to protected; no match is not protected.
func (m *Matcher) Protected(path []string) bool {
	p := longestPrefix(m.protected, path)
	if p == 0 {
		return false
	}
	return p >= longestPrefix(m.allowed, path)
}

// AllowedPackages returns the configured carve-outs.
func (m *Matcher) AllowedPackages() []string {
	return slices.Clone(m.allowedNames)
}

// ProtectedPackages returns the effective protected packages.
func (m *Matcher) ProtectedPackages() []string {
	return slices.Clone(m.protectedNames)
}

// SystemAllowed reports whether modules in package "system" are accessible.
func (m *Matcher) SystemAllowed() bool {
	return !m.Protected([]string{"system"})
}

func longestPrefix(entries [][]string, path []string) int {
	best := 0
	for _, e := range entries {
		if len(e) > best && len(e) <= len(path) && slices.Equal(e, path[:len(e)]) {
			best = len(e)
		}
	}
	return best
}
