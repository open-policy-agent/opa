// Copyright 2020 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

// Package compile implements bundles compilation and linking.
package compile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	bundleUtils "github.com/open-policy-agent/opa/internal/bundle"
	"github.com/open-policy-agent/opa/internal/compiler/wasm"
	"github.com/open-policy-agent/opa/internal/debug"
	"github.com/open-policy-agent/opa/internal/planner"
	"github.com/open-policy-agent/opa/internal/ref"
	initload "github.com/open-policy-agent/opa/internal/runtime/init"
	"github.com/open-policy-agent/opa/internal/wasm/encoding"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/ir"
	"github.com/open-policy-agent/opa/v1/loader"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/storage/inmem"
	"github.com/open-policy-agent/opa/v1/util"
)

const (
	// TargetRego is the default target. The source rego is copied (potentially
	// rewritten for optimization purpsoes) into the bundle. The target supports
	// base documents.
	TargetRego = "rego"

	// TargetWasm is an alternative target that compiles the policy into a wasm
	// module instead of Rego. The target supports base documents.
	TargetWasm = "wasm"

	// TargetPlan is an altertive target that compiles the policy into an
	// imperative query plan that can be further transpiled or interpreted.
	TargetPlan = "plan"
)

// Plan output formats. Only meaningful when Target == TargetPlan.
const (
	PlanFormatJSON  = "json"
	PlanFormatProto = "proto"
)

// PlanFormats contains the list of plan output formats supported by the compiler.
var PlanFormats = []string{PlanFormatJSON, PlanFormatProto}

// PlanAddonUnplannedRules is a plan addon that also includes a list of locations for
// unplanned rules for coverage reporting.
const PlanAddonUnplannedRules = "unplanned_rules"

// PlanAddons contains the list of plan addons supported by the compiler.
var PlanAddons = []string{PlanAddonUnplannedRules}

// Targets contains the list of targets supported by the compiler.
var Targets = []string{
	TargetRego,
	TargetWasm,
	TargetPlan,
}

const resultVar = ast.Var("result")

// Compiler implements bundle compilation and linking.
type Compiler struct {
	capabilities                 *ast.Capabilities          // the capabilities that compiled policies may require
	bundle                       *bundle.Bundle             // the bundle that the compiler operates on
	revision                     *string                    // the revision to set on the output bundle
	asBundle                     bool                       // whether to assume bundle layout on file loading or not
	pruneUnused                  bool                       // whether to extend the entrypoint set for semantic equivalence of built bundles
	filter                       loader.Filter              // filter to apply to file loader
	paths                        []string                   // file paths to load. TODO(tsandall): add support for supplying readers for embedded users.
	entrypoints                  orderedStringSet           // policy entrypoints required for optimization and certain targets
	roots                        []string                   // optionally, bundle roots can be provided
	useRegoAnnotationEntrypoints bool                       // allow compiler to late-bind entrypoints from annotated rules in policies.
	optimizationLevel            int                        // how aggressive should optimization be
	target                       string                     // target type (wasm, rego, etc.)
	planFormat                   string                     // plan output format (json or proto)
	output                       *io.Writer                 // output stream to write bundle to
	entrypointrefs               []*ast.Term                // validated entrypoints computed from default decision or manually supplied entrypoints
	compiler                     *ast.Compiler              // rego ast compiler used for semantic checks and rewriting
	policy                       *ir.Policy                 // planner output when wasm or plan targets are enabled
	debug                        debug.Debug                // optionally outputs debug information produced during build
	enablePrintStatements        bool                       // optionally enable rego print statements
	bvc                          *bundle.VerificationConfig // represents the key configuration used to verify a signed bundle
	bsc                          *bundle.SigningConfig      // represents the key configuration used to generate a signed bundle
	keyID                        string                     // represents the name of the default key used to verify a signed bundle
	enableBundleLazyLoadingMode  bool                       // bundle lazy loading mode
	metadata                     *map[string]any            // represents additional data included in .manifest file
	generated                    bool                       // see WithGenerated
	compiledRules                bool                       // see WithCompiledRules
	fsys                         fs.FS                      // file system to use when loading paths
	ns                           string
	regoVersion                  ast.RegoVersion
	followSymlinks               bool      // optionally follow symlinks in the bundle directory when building the bundle
	externalRefs                 []ast.Ref // external entrypoints provided dynamically
	planAddons                   []string  // optional extra contents to include in the plan (e.g. unplanned_rules)
}

// New returns a new compiler instance that can be invoked.
func New() *Compiler {
	return &Compiler{
		asBundle:          false,
		optimizationLevel: 0,
		target:            TargetRego,
		planFormat:        PlanFormatJSON,
		debug:             debug.Discard(),
		regoVersion:       ast.DefaultRegoVersion,
	}
}

// WithRevision sets the revision to include in the output bundle manifest.
func (c *Compiler) WithRevision(r string) *Compiler {
	c.revision = &r
	return c
}

// WithAsBundle sets file loading mode on the compiler.
func (c *Compiler) WithAsBundle(enabled bool) *Compiler {
	c.asBundle = enabled
	return c
}

// WithPruneUnused will make rules be ignored that are defined on the same
// package as the entrypoint, but that are not in the entrypoint set.
//
// Notably this includes functions (they can't be entrypoints) and causes
// the built bundle to no longer be semantically equivalent to the bundle built
// without wasm.
//
// This affects the 'wasm' and 'plan' targets only. It has no effect on
// building 'rego' bundles, i.e., "ordinary bundles".
func (c *Compiler) WithPruneUnused(enabled bool) *Compiler {
	c.pruneUnused = enabled
	return c
}

// WithEntrypoints sets the policy entrypoints on the compiler. Entrypoints tell the
// compiler what rules to expect and where optimizations can be targeted. The wasm
// target requires at least one entrypoint as does optimization.
func (c *Compiler) WithEntrypoints(e ...string) *Compiler {
	c.entrypoints = c.entrypoints.Append(e...)
	return c
}

// WithRegoAnnotationEntrypoints allows the compiler to late-bind entrypoints, based
// on Rego entrypoint annotations. The rules tagged with entrypoint annotations are
// added to the global list of entrypoints before optimizations/target compilation.
func (c *Compiler) WithRegoAnnotationEntrypoints(enabled bool) *Compiler {
	c.useRegoAnnotationEntrypoints = enabled
	return c
}

// WithOptimizationLevel sets the optimization level on the compiler. By default
// optimizations are disabled. Higher levels apply more aggressive optimizations
// but can take longer.
func (c *Compiler) WithOptimizationLevel(n int) *Compiler {
	c.optimizationLevel = n
	return c
}

// WithTarget sets the output target type to use.
func (c *Compiler) WithTarget(t string) *Compiler {
	c.target = t
	return c
}

// WithPlanFormat sets the wire-format (json or proto) for plan-target builds.
func (c *Compiler) WithPlanFormat(f string) *Compiler {
	c.planFormat = f
	return c
}

// WithOutput sets the output stream to write the bundle to.
func (c *Compiler) WithOutput(w io.Writer) *Compiler {
	c.output = &w
	return c
}

// WithDebug sets the output stream to write debug info to.
func (c *Compiler) WithDebug(sink io.Writer) *Compiler {
	if sink != nil {
		c.debug = debug.New(sink)
	}
	return c
}

// WithEnablePrintStatements enables print statements inside of modules compiled
// by the compiler. If print statements are not enabled, calls to print() are
// erased at compile-time.
func (c *Compiler) WithEnablePrintStatements(yes bool) *Compiler {
	c.enablePrintStatements = yes
	return c
}

// WithExternalRefs sets the external entrypoints that are provided dynamically.
func (c *Compiler) WithExternalRefs(refs []ast.Ref) *Compiler {
	c.externalRefs = refs
	return c
}

// WithPaths adds input filepaths to read policy and data from.
func (c *Compiler) WithPaths(p ...string) *Compiler {
	c.paths = append(c.paths, p...)
	return c
}

// WithFilter sets the loader filter to use when reading non-bundle input files.
func (c *Compiler) WithFilter(filter loader.Filter) *Compiler {
	c.filter = filter
	return c
}

// WithBundle sets the input bundle to compile. This should be used as an
// alternative to reading from paths. This function overrides any file
// loading options.
func (c *Compiler) WithBundle(b *bundle.Bundle) *Compiler {
	c.bundle = b
	return c
}

// WithBundleVerificationConfig sets the key configuration to use to verify a signed bundle
func (c *Compiler) WithBundleVerificationConfig(config *bundle.VerificationConfig) *Compiler {
	c.bvc = config
	return c
}

// WithBundleSigningConfig sets the key configuration to use to generate a signed bundle
func (c *Compiler) WithBundleSigningConfig(config *bundle.SigningConfig) *Compiler {
	c.bsc = config
	return c
}

// WithBundleVerificationKeyID sets the key to use to verify a signed bundle.
// If provided, the "keyid" claim in the bundle signature, will be set to this value
func (c *Compiler) WithBundleVerificationKeyID(keyID string) *Compiler {
	c.keyID = keyID
	return c
}

// WithBundleLazyLoadingMode sets the additional data to be included in .manifest
func (c *Compiler) WithBundleLazyLoadingMode(mode bool) *Compiler {
	c.enableBundleLazyLoadingMode = mode
	return c
}

// WithCapabilities sets the capabilities to use while checking policies.
func (c *Compiler) WithCapabilities(capabilities *ast.Capabilities) *Compiler {
	c.capabilities = capabilities
	return c
}

// WithFollowSymlinks sets whether or not to follow symlinks in the bundle directory when building the bundle
func (c *Compiler) WithFollowSymlinks(yes bool) *Compiler {
	c.followSymlinks = yes
	return c
}

// WithMetadata sets the additional data to be included in .manifest
func (c *Compiler) WithMetadata(metadata *map[string]any) *Compiler {
	c.metadata = metadata
	return c
}

// WithGenerated marks the output bundle's policies as generated code, as
// "generated": true in its manifest does. Experimental.
func (c *Compiler) WithGenerated(yes bool) *Compiler {
	c.generated = yes
	return c
}

// WithCompiledRules compiles the output bundle's large rule sets into it, as
// "compiled": true in its manifest does: see bundle.Bundle.CompileRules. Only
// for the rego target. Experimental.
func (c *Compiler) WithCompiledRules(yes bool) *Compiler {
	c.compiledRules = yes
	return c
}

// WithRoots sets the roots to include in the output bundle manifest.
func (c *Compiler) WithRoots(r ...string) *Compiler {
	c.roots = append(c.roots, r...)
	return c
}

// WithFS sets the file system to use when loading paths
func (c *Compiler) WithFS(fsys fs.FS) *Compiler {
	c.fsys = fsys
	return c
}

// WithPartialNamespace sets the namespace to use for partial evaluation results
func (c *Compiler) WithPartialNamespace(ns string) *Compiler {
	c.ns = ns
	return c
}

func (c *Compiler) WithRegoVersion(v ast.RegoVersion) *Compiler {
	c.regoVersion = v
	return c
}

// WithPlanAddons sets optional extra data to include in the generated plan.
// The only supported value is "unplanned_rules".
func (c *Compiler) WithPlanAddons(contents []string) *Compiler {
	c.planAddons = contents
	return c
}

func addEntrypointsFromAnnotations(c *Compiler, arefs []*ast.AnnotationsRef) error {
	for _, aref := range arefs {
		var entrypoint ast.Ref
		scope := aref.Annotations.Scope

		if aref.Annotations.Entrypoint {
			// Build up the entrypoint path from either package path or rule.
			switch scope {
			case "package":
				if p := aref.GetPackage(); p != nil {
					entrypoint = p.Path
				}
			case "document":
				if r := aref.GetRule(); r != nil {
					entrypoint = r.Ref().GroundPrefix()
				}
			default:
				continue // Wrong scope type. Bail out early.
			}

			// Get a slash-based path, as with a CLI-provided entrypoint. Segments
			// are percent-encoded so a "/" within a segment can be told apart from
			// a path separator.
			escapedPath, err := storage.NewPathForRef(entrypoint)
			if err != nil {
				return err
			}
			slashPath := escapedPath.String()[1:]

			// Add new entrypoints to the appropriate places. Names are not
			// deduplicated here: CLI names are unescaped while these are escaped,
			// so dedupEntrypointRefs drops duplicates by ref to keep both slices aligned.
			c.entrypoints = append(c.entrypoints, slashPath)
			c.entrypointrefs = append(c.entrypointrefs, ast.NewTerm(entrypoint))
		}
	}

	return nil
}

// Build compiles and links the input files and outputs a bundle to the writer.
func (c *Compiler) Build(ctx context.Context) error {

	if c.regoVersion == ast.RegoUndefined {
		return errors.New("rego-version not set")
	}

	if !slices.Contains(PlanFormats, c.planFormat) {
		return fmt.Errorf("unsupported plan format %q (want one of %v)", c.planFormat, PlanFormats)
	}
	if c.planFormat != PlanFormatJSON && c.target != TargetPlan {
		return fmt.Errorf("plan format %q is only valid with target %q", c.planFormat, TargetPlan)
	}

	for _, addon := range c.planAddons {
		if !slices.Contains(PlanAddons, addon) {
			return fmt.Errorf("unsupported plan addon %q (want one of %v)", addon, PlanAddons)
		}
	}
	if len(c.planAddons) > 0 && c.target != TargetPlan {
		return fmt.Errorf("plan addons are only valid with target %q", TargetPlan)
	}

	if err := c.init(); err != nil {
		return err
	}

	// Fail early if not using Rego annotation entrypoints.
	if !c.useRegoAnnotationEntrypoints {
		if err := c.checkNumEntrypoints(); err != nil {
			return err
		}
	}

	if err := c.initBundle(false); err != nil {
		return err
	}

	// Extract annotations, and generate new entrypoints as needed.
	if c.useRegoAnnotationEntrypoints {
		moduleList := make([]*ast.Module, 0, len(c.bundle.Modules))
		for _, modfile := range c.bundle.Modules {
			moduleList = append(moduleList, modfile.Parsed)
		}
		as, errs := ast.BuildAnnotationSet(moduleList)
		if len(errs) > 0 {
			return errs
		}
		ar := as.Flatten()

		// Patch in entrypoints from Rego annotations.
		err := addEntrypointsFromAnnotations(c, ar)
		if err != nil {
			return err
		}
	}

	// Ensure we have at least one valid entrypoint, or fail before compilation.
	if err := c.checkNumEntrypoints(); err != nil {
		return err
	}

	// Dedup entrypoint refs, if both CLI and entrypoint metadata annotations
	// were used.
	if err := c.dedupEntrypointRefs(); err != nil {
		return err
	}

	if err := c.optimize(ctx); err != nil {
		return err
	}

	switch c.target {
	case TargetWasm:
		if err := c.compileWasm(ctx); err != nil {
			return err
		}
	case TargetPlan:
		if err := c.compilePlan(ctx); err != nil {
			return err
		}

		var (
			bs       []byte
			planPath string
			err      error
		)
		switch c.planFormat {
		case PlanFormatProto:
			// Deterministic for byte-identical plan.pb across builds.
			pbPolicy, perr := ir.PolicyToProto(c.policy)
			if perr != nil {
				return perr
			}
			bs, err = proto.MarshalOptions{Deterministic: true}.Marshal(pbPolicy)
			planPath = bundle.PlanProtoFile
		case PlanFormatJSON:
			bs, err = json.Marshal(c.policy)
			planPath = bundle.PlanFile
		}
		if err != nil {
			return err
		}

		// The new plan replaces any plans from input bundles, which are stale.
		c.bundle.PlanModules = []bundle.PlanModuleFile{{
			Path: planPath,
			URL:  planPath,
			Raw:  bs,
		}}
	case TargetRego:
		// Only planning reads the compiler, so it needn't outlive the build.
		c.compiler = nil
	}

	if c.revision != nil {
		c.bundle.Manifest.Revision = *c.revision
	}

	if c.metadata != nil {
		c.bundle.Manifest.Metadata = *c.metadata
	}
	c.bundle.Manifest.Generated = c.bundle.Manifest.Generated || c.generated
	c.bundle.Manifest.Compiled = c.bundle.Manifest.Compiled || c.compiledRules

	c.bundle.SetManifestProto(c.target == TargetPlan && c.planFormat == PlanFormatProto)

	if err := c.bundle.FormatModulesWithOptions(bundle.BundleFormatOptions{
		RegoVersion:               c.regoVersion,
		Capabilities:              c.capabilities,
		PreserveModuleRegoVersion: true,
	}); err != nil {
		return err
	}

	// After formatting, so that the keys of the compiled rules are those of the
	// source written.
	if c.bundle.Manifest.Compiled && c.target == TargetRego {
		if err := c.bundle.CompileRules(c.capabilities, c.debug.Writer()); err != nil {
			return err
		}
	}

	if c.bsc != nil {
		if err := c.bundle.GenerateSignature(c.bsc, c.keyID, false); err != nil {
			return err
		}
	}

	if c.output == nil {
		return nil
	}

	return bundle.NewWriter(*c.output).Write(*c.bundle)
}

func (c *Compiler) init() error {
	if c.capabilities == nil {
		c.capabilities = ast.CapabilitiesForThisVersion()
	}

	if !slices.Contains(Targets, c.target) {
		return fmt.Errorf("invalid target %q", c.target)
	}

	for _, e := range c.entrypoints {
		r, err := ref.ParseDataPath(e)
		if err != nil {
			return fmt.Errorf("entrypoint %v not valid: use <package>/<rule>", e)
		}

		c.entrypointrefs = append(c.entrypointrefs, ast.NewTerm(r))
	}

	return nil
}

// Once the bundle has been loaded, we can check the entrypoint counts.
func (c *Compiler) checkNumEntrypoints() error {
	if c.optimizationLevel > 0 && len(c.entrypointrefs) == 0 {
		return errors.New("bundle optimizations require at least one entrypoint")
	}

	// Rego target does not require an entrypoint. Others currently do.
	if c.target != TargetRego && len(c.entrypointrefs) == 0 {
		return fmt.Errorf("%s compilation requires at least one entrypoint", c.target)
	}

	return nil
}

// Note(philipc): When an entrypoint is provided on the CLI and from an
// entrypoint annotation, it can lead to duplicates in the slice of
// entrypoint refs. This can cause panics down the line due to c.entrypoints
// being a different length than c.entrypointrefs. As a result, we have to
// trim out the duplicates, from the names and refs together so they stay aligned.
func (c *Compiler) dedupEntrypointRefs() error {
	newEntrypoints := make(orderedStringSet, 0, len(c.entrypoints))
	newEntrypointRefs := make([]*ast.Term, 0, len(c.entrypointrefs))
	entrypointRefSet := make(map[string]struct{}, len(c.entrypointrefs))
	for i, r := range c.entrypointrefs {
		refString := r.String()
		// Store only the first index in the list that matches.
		if _, ok := entrypointRefSet[refString]; !ok {
			entrypointRefSet[refString] = struct{}{}
			newEntrypoints = append(newEntrypoints, c.entrypoints[i])
			newEntrypointRefs = append(newEntrypointRefs, c.entrypointrefs[i])
		}
	}
	c.entrypoints = newEntrypoints
	c.entrypointrefs = newEntrypointRefs
	return nil
}

// Bundle returns the compiled bundle. This function can be called to retrieve the
// output of the compiler (as an alternative to having the bundle written to a stream.)
func (c *Compiler) Bundle() *bundle.Bundle {
	return c.bundle
}

func (c *Compiler) initBundle(usePath bool) error {
	// If the bundle is already set, skip file loading.
	if c.bundle != nil {
		return nil
	}

	// TODO(tsandall): the metrics object should passed through here so we that
	// we can track read and parse times.

	load, err := initload.LoadPathsForRegoVersion(
		ast.ParserOptions{
			RegoVersion:       c.regoVersion,
			ProcessAnnotation: c.useRegoAnnotationEntrypoints,
			Capabilities:      c.capabilities,
		},
		c.paths,
		c.filter,
		c.asBundle,
		c.bvc,
		false,
		c.enableBundleLazyLoadingMode,
		c.followSymlinks,
		c.fsys)
	if err != nil {
		return fmt.Errorf("load error: %w", err)
	}

	if c.asBundle {
		names := util.KeysSorted(load.Bundles)

		bundles := make([]*bundle.Bundle, 0, len(names))
		prefixes := make(map[string]string, len(names))
		for _, k := range names {
			// Merged bundles are placed under the path they were loaded from.
			var prefix string
			if len(names) > 1 {
				if prefix, err = bundleUtils.MergedBundlePrefix(k); err != nil {
					return err
				}
				if other, ok := prefixes[prefix]; ok {
					return fmt.Errorf("bundles %q and %q would both be placed under %q", other, k, prefix)
				}
				prefixes[prefix] = k
			}
			placeBundle(load.Bundles[k], prefix)
			bundles = append(bundles, load.Bundles[k])
		}

		result, err := bundle.MergeWithRegoVersion(bundles, c.regoVersion, usePath)
		if err != nil {
			return fmt.Errorf("bundle merge failed: %v", err)
		}

		// Merging needed the pre-merge paths. Now match the merged manifest's file_rego_versions keys.
		for i := range result.Modules {
			if result.Modules[i].RelativePath != "" {
				result.Modules[i].RelativePath = result.Modules[i].URL
			}
		}

		c.bundle = result
		return nil
	}

	// TODO(tsandall): roots could be automatically inferred based on the packages and data
	// contents. That would require changes to the loader to preserve the
	// locations where base documents were mounted under data.
	result := &bundle.Bundle{}
	result.SetRegoVersion(c.regoVersion)
	if len(c.roots) > 0 {
		result.Manifest.Roots = &c.roots
	}

	result.Manifest.Init()
	result.Data = load.Files.Documents

	for _, module := range util.KeysSorted(load.Files.Modules) {
		path := filepath.ToSlash(load.Files.Modules[module].Name)
		result.Modules = append(result.Modules, bundle.ModuleFile{
			URL:    path,
			Path:   path,
			Parsed: load.Files.Modules[module].Parsed,
			Raw:    load.Files.Modules[module].Raw,
		})
	}

	c.bundle = result

	return nil
}

// placeBundle sets the output paths of the bundle's files relative to its
// root, under prefix. Module disk paths are kept for error reporting.
func placeBundle(b *bundle.Bundle, prefix string) {
	for i := range b.Modules {
		if b.Modules[i].RelativePath != "" {
			b.Modules[i].URL = path.Join("/", prefix, b.Modules[i].RelativePath)
		}
	}
	// Wasm and plan paths are already relative to the bundle root.
	for i := range b.WasmModules {
		if prefix != "" {
			b.WasmModules[i].Path = path.Join("/", prefix, b.WasmModules[i].Path)
		}
		b.WasmModules[i].URL = b.WasmModules[i].Path
	}
	for i := range b.PlanModules {
		if prefix != "" {
			b.PlanModules[i].Path = path.Join("/", prefix, b.PlanModules[i].Path)
		}
		b.PlanModules[i].URL = b.PlanModules[i].Path
	}
	if prefix != "" {
		for i := range b.Manifest.WasmResolvers {
			b.Manifest.WasmResolvers[i].Module = path.Join("/", prefix, b.Manifest.WasmResolvers[i].Module)
		}
	}
}

func (c *Compiler) optimize(ctx context.Context) error {
	if c.optimizationLevel <= 0 {
		if c.target == TargetRego && (c.bundle.Manifest.Compiled || c.compiledRules) {
			// Compiling the rule sets compiles, and so checks, the policies too.
			return nil
		}
		var err error
		c.compiler, err = compile(c.capabilities, c.bundle, c.debug, c.enablePrintStatements, ast.EvalModeIR)
		return err
	}

	o := newOptimizer(c.capabilities, c.bundle).
		WithEntrypoints(c.entrypointrefs).
		WithDebug(c.debug.Writer()).
		WithShallowInlining(c.optimizationLevel <= 1).
		WithEnablePrintStatements(c.enablePrintStatements).
		WithRegoVersion(c.regoVersion)

	if c.ns != "" {
		o = o.WithPartialNamespace(c.ns)
	}

	err := o.Do(ctx)
	if err != nil {
		return err
	}

	c.bundle = o.Bundle()

	return nil
}

func (c *Compiler) compilePlan(context.Context) error {

	// Lazily compile the modules if needed. If optimizations were run, the
	// AST compiler will not be set because the default target does not require it.
	if c.compiler == nil {
		var err error
		c.compiler, err = compile(c.capabilities, c.bundle, c.debug, c.enablePrintStatements, ast.EvalModeIR)
		if err != nil {
			return err
		}
	}

	if !c.pruneUnused {
		// Find transitive dependents of entrypoints and add them to the set to compile.
		//
		// NOTE(tsandall): We compile entrypoints because the evaluator does not support
		// evaluation of wasm-compiled rules when 'with' statements are in-scope. Compiling
		// out the dependents avoids the need to support that case for now.
		deps := map[*ast.Rule]struct{}{}
		for i := range c.entrypointrefs {
			transitiveDocumentDependents(c.compiler, c.entrypointrefs[i], deps)
		}

		extras := ast.NewSet()
		for rule := range deps {
			extras.Add(ast.NewTerm(rule.Module.Package.Path.Extend(rule.Head.Ref().GroundPrefix())))
		}

		sorted := extras.Sorted()

		for i := range sorted.Len() {
			p, err := sorted.Elem(i).Value.(ast.Ref).Ptr()
			if err != nil {
				return err
			}

			if !c.entrypoints.Contains(p) {
				c.entrypoints = append(c.entrypoints, p)
				c.entrypointrefs = append(c.entrypointrefs, sorted.Elem(i))
			}
		}
	}

	// Create query sets for each of the entrypoints.
	resultSym := ast.NewTerm(resultVar)
	queries := make([]planner.QuerySet, len(c.entrypointrefs))
	var unmappedEntrypoints []string

	for i := range c.entrypointrefs {
		qc := c.compiler.QueryCompiler()
		query := ast.NewBody(ast.Equality.Expr(resultSym, c.entrypointrefs[i]))
		compiled, err := qc.Compile(query)
		if err != nil {
			return err
		}

		if len(c.compiler.GetRules(c.entrypointrefs[i].Value.(ast.Ref))) == 0 {
			unmappedEntrypoints = append(unmappedEntrypoints, c.entrypoints[i])
		}

		queries[i] = planner.QuerySet{
			Name:          c.entrypoints[i],
			Queries:       []ast.Body{compiled},
			RewrittenVars: qc.RewrittenVars(),
		}
	}

	if len(unmappedEntrypoints) > 0 {
		return fmt.Errorf("entrypoint %q does not refer to a rule or policy decision", unmappedEntrypoints[0])
	}

	// Prepare modules and builtins for the planner.
	// We sort the list of module names here to ensure a deterministic
	// output ordering for the planner.
	modules := make([]*ast.Module, 0, len(c.compiler.Modules))
	for _, name := range util.KeysSorted(c.compiler.Modules) {
		modules = append(modules, c.compiler.Modules[name])
	}

	builtins := make(map[string]*ast.Builtin, len(c.capabilities.Builtins))
	for _, bi := range c.capabilities.Builtins {
		builtins[bi.Name] = bi
	}

	// Plan the query sets.
	p := planner.New().
		WithQueries(queries).
		WithModules(modules).
		WithBuiltinDecls(builtins).
		WithDebug(c.debug.Writer()).
		WithUnplannedRules(slices.Contains(c.planAddons, PlanAddonUnplannedRules))
	policy, err := p.Plan()
	if err != nil {
		return err
	}

	// dump policy IR (if "debug" wasn't requested, debug.Writer will discard it)
	err = ir.Pretty(c.debug.Writer(), policy)
	if err != nil {
		return err
	}

	c.policy = policy

	return nil
}

func (c *Compiler) compileWasm(ctx context.Context) error {

	compiler := wasm.New()

	found := false
	have := compiler.ABIVersion()
	if c.capabilities.WasmABIVersions == nil { // discern nil from len=0
		c.debug.Printf("no wasm ABI versions in capabilities, building for %v", have)
		found = true
	}
	for _, v := range c.capabilities.WasmABIVersions {
		if v.Version == have.Version && v.Minor <= have.Minor {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("compiler ABI version not in capabilities (have %v, want %d)",
			c.capabilities.WasmABIVersions,
			compiler.ABIVersion(),
		)
	}

	if err := c.compilePlan(ctx); err != nil {
		return err
	}

	// Compile the policy into a wasm binary.
	m, err := compiler.WithPolicy(c.policy).WithDebug(c.debug.Writer()).Compile()
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	if err := encoding.WriteModule(&buf, m); err != nil {
		return err
	}

	modulePath := bundle.WasmFile

	c.bundle.WasmModules = []bundle.WasmModuleFile{{
		URL:  modulePath,
		Path: modulePath,
		Raw:  buf.Bytes(),
	}}

	flattenedAnnotations := c.compiler.GetAnnotationSet().Flatten()

	// The new module replaces any wasm modules from input bundles, so their
	// resolvers are stale too.
	c.bundle.Manifest.WasmResolvers = nil

	// Each entrypoint needs an entry in the manifest
	for i, e := range c.entrypointrefs {
		entrypointPath := c.entrypoints[i]

		var annotations []*ast.Annotations
		if !c.isPackage(e) {
			annotations = findAnnotationsForTerm(e, flattenedAnnotations)
		}

		c.bundle.Manifest.WasmResolvers = append(c.bundle.Manifest.WasmResolvers, bundle.WasmResolver{
			Module:      util.WithPrefix(modulePath, "/"),
			Entrypoint:  entrypointPath,
			Annotations: annotations,
		})
	}

	// Remove the entrypoints from remaining source rego files
	return pruneBundleEntrypoints(c.bundle, c.entrypointrefs)
}

func (c *Compiler) isPackage(term *ast.Term) bool {
	for _, m := range c.compiler.Modules {
		if m.Package.Path.Equal(term.Value) {
			return true
		}
	}
	return false
}

// findAnnotationsForTerm returns a slice of all annotations directly associated with the given term.
func findAnnotationsForTerm(term *ast.Term, annotationRefs []*ast.AnnotationsRef) []*ast.Annotations {
	r, ok := term.Value.(ast.Ref)
	if !ok {
		return nil
	}

	var result []*ast.Annotations

	for _, ar := range annotationRefs {
		if r.Equal(ar.Path) {
			result = append(result, ar.Annotations)
		}
	}

	return result
}

// pruneAnnotationsAndComments filters out annotations and their associated comments based on a predicate.
// It returns the kept annotations and kept comments.
func pruneAnnotationsAndComments(
	module *ast.Module,
	shouldDiscard func(*ast.Annotations) bool,
) ([]*ast.Annotations, []*ast.Comment) {
	keepAnnotations := slices.DeleteFunc(slices.Clone(module.Annotations), shouldDiscard)

	var keepComments []*ast.Comment
	for _, comment := range module.Comments {
		// Location-less comments can't be matched to annotations; the formatter drops them anyway.
		if comment.Location == nil || slices.ContainsFunc(keepAnnotations, func(a *ast.Annotations) bool {
			return a.Location != nil && comment.Location.Row >= a.Location.Row &&
				comment.Location.Row <= a.EndLoc().Row
		}) {
			keepComments = append(keepComments, comment)
		}
	}

	return keepAnnotations, keepComments
}

// pruneBundleEntrypoints will modify modules in the provided bundle to remove
// rules matching the entrypoints along with injecting import statements to
// preserve their ability to compile.
func pruneBundleEntrypoints(b *bundle.Bundle, entrypointrefs []*ast.Term) error {

	// For each package path keep a list of new imports to add.
	requiredImports := map[string][]*ast.Import{}

	for _, entrypoint := range entrypointrefs {
		for i := range len(b.Modules) {
			mf := &b.Modules[i]

			// Drop any rules that match the entrypoint path.
			var rules []*ast.Rule
			for _, rule := range mf.Parsed.Rules {
				rulePath := rule.Module.Package.Path.Extend(rule.Head.Ref().GroundPrefix())
				if !rulePath.Equal(entrypoint.Value) {
					rules = append(rules, rule)
				} else {
					pkgPath := rule.Module.Package.Path.String()
					newImport := &ast.Import{Path: ast.NewTerm(rulePath)}
					shouldAdd := true
					currentImports := requiredImports[pkgPath]
					for _, imp := range currentImports {
						if imp.Equal(newImport) {
							shouldAdd = false
							break
						}
					}
					if shouldAdd {
						requiredImports[pkgPath] = append(currentImports, newImport)
					}
				}
			}

			// Prune annotations and comments for entrypoint rules, but not for
			// packages: the package is always retained in the bundle.
			annotations, comments := pruneAnnotationsAndComments(mf.Parsed, func(annotation *ast.Annotations) bool {
				return annotation.GetTargetPath().Equal(entrypoint.Value) &&
					!mf.Parsed.Package.Path.Equal(entrypoint.Value)
			})

			// If any rules or annotations were dropped update the module accordingly
			if len(rules) != len(mf.Parsed.Rules) || len(comments) != len(mf.Parsed.Comments) {
				mf.Parsed.Rules = rules
				mf.Parsed.Annotations = annotations
				mf.Parsed.Comments = comments
				// Remove the original raw source, we're editing the AST
				// directly, so it won't be in sync anymore.
				mf.Raw = nil
			}
		}
	}

	// Any packages which had rules removed need an import injected for the
	// removed rule to keep the policies valid.
	for i := range len(b.Modules) {
		mf := &b.Modules[i]
		pkgPath := mf.Parsed.Package.Path.String()
		if imports, ok := requiredImports[pkgPath]; ok {
			mf.Raw = nil
			mf.Parsed.Imports = append(mf.Parsed.Imports, imports...)
		}
	}

	return nil
}

type invalidEntrypointErr struct {
	Entrypoint *ast.Term
	Msg        string
}

func (err invalidEntrypointErr) Error() string {
	return fmt.Sprintf("invalid entrypoint %v: %s", err.Entrypoint, err.Msg)
}

type undefinedEntrypointErr struct {
	Entrypoint *ast.Term
}

func (err undefinedEntrypointErr) Error() string {
	return fmt.Sprintf("undefined entrypoint %v", err.Entrypoint)
}

type optimizer struct {
	capabilities          *ast.Capabilities
	bundle                *bundle.Bundle
	compiler              *ast.Compiler
	entrypoints           []*ast.Term
	nsprefix              string
	resultsymprefix       string
	outputprefix          string
	shallow               bool
	debug                 debug.Debug
	enablePrintStatements bool
	regoVersion           ast.RegoVersion
}

func newOptimizer(c *ast.Capabilities, b *bundle.Bundle) *optimizer {
	return &optimizer{
		capabilities:    c,
		bundle:          b,
		nsprefix:        "partial",
		resultsymprefix: ast.WildcardPrefix,
		outputprefix:    "optimized",
		debug:           debug.Discard(),
	}
}

func (o *optimizer) WithDebug(sink io.Writer) *optimizer {
	if sink != nil {
		o.debug = debug.New(sink)
	}
	return o
}

func (o *optimizer) WithEnablePrintStatements(yes bool) *optimizer {
	o.enablePrintStatements = yes
	return o
}

func (o *optimizer) WithEntrypoints(es []*ast.Term) *optimizer {
	o.entrypoints = es
	return o
}

func (o *optimizer) WithShallowInlining(yes bool) *optimizer {
	o.shallow = yes
	return o
}

func (o *optimizer) WithPartialNamespace(ns string) *optimizer {
	o.nsprefix = ns
	return o
}

func (o *optimizer) WithRegoVersion(regoVersion ast.RegoVersion) *optimizer {
	o.regoVersion = regoVersion
	return o
}

func (o *optimizer) Do(ctx context.Context) error {

	// NOTE(tsandall): if there are multiple entrypoints, copy the bundle because
	// if any of the optimization steps fail, we do not want to leave the caller's
	// bundle in a partially modified state.
	if len(o.entrypoints) > 1 {
		cpy := o.bundle.Copy()
		o.bundle = &cpy
	}

	// initialize other inputs to the optimization process (store, symbols, etc.)
	data := o.bundle.Data
	if data == nil {
		data = map[string]any{}
	}

	store := inmem.NewFromObjectWithOpts(data, inmem.OptRoundTripOnWrite(false))
	resultsym := ast.VarTerm(o.resultsymprefix + "__result__")
	usedFilenames := map[string]int{}
	var unknowns []*ast.Term

	// NOTE(tsandall): the entrypoints are optimized in order so that the optimization
	// of entrypoint[1] sees the optimization of entrypoint[0] and so on. This is needed
	// because otherwise the optimization outputs (e.g., support rules) would have to
	// merged somehow. Instead of dealing with that, just run the optimizations in the
	// order the user supplied the entrypoints in.
	// FIXME: entrypoint order is not user defined when declared as annotations.
	for i, e := range o.entrypoints {

		if r := e.Value.(ast.Ref); len(r) <= 2 {
			// To create a support module for the query, it must be possible to split the entrypoint ref into two parts;
			// one for the package ref; and one for the rule name/ref. The package part must be two terms in size, as the first term
			// is always the 'data' root. The rule name/ref must be at least one term in size.
			return invalidEntrypointErr{
				Entrypoint: e,
				Msg:        "to create optimized support module, the entrypoint ref must have at least two components in addition to the 'data' root",
			}
		}

		var err error
		// Partial evaluation evaluates with this compiler.
		o.compiler, err = compile(o.capabilities, o.bundle, o.debug, o.enablePrintStatements, ast.EvalModeTopdown)
		if err != nil {
			return err
		}

		if unknowns == nil {
			unknowns = o.findUnknowns()
		}

		required := o.findRequiredDocuments(e, unknowns)

		r := rego.New(
			rego.ParsedQuery(ast.NewBody(ast.Equality.Expr(resultsym, e))),
			rego.PartialNamespace(o.nsprefix),
			rego.DisableInlining(required),
			rego.ShallowInlining(o.shallow),
			rego.SkipPartialNamespace(true),
			rego.ParsedUnknowns(unknowns),
			rego.Compiler(o.compiler),
			rego.Store(store),
			rego.Capabilities(o.capabilities),
			rego.SetRegoVersion(o.regoVersion),
		)

		o.debug.Printf("optimizer: entrypoint: %v", e)
		o.debug.Printf("  partial-namespace: %v", o.nsprefix)
		o.debug.Printf("  disable-inlining: %v", required)
		o.debug.Printf("  shallow-inlining: %v", o.shallow)

		for i := range unknowns {
			o.debug.Printf("  unknown: %v", unknowns[i])
		}

		pq, err := r.Partial(ctx)
		if err != nil {
			return err
		}

		// NOTE(tsandall): this might be a bit too strict but in practice it's
		// unlikely users will want to ignore undefined entrypoints. make this
		// optional in the future.
		if len(pq.Queries) == 0 {
			return undefinedEntrypointErr{Entrypoint: e}
		}

		if module := o.getSupportForEntrypoint(pq.Queries, e, resultsym); module != nil {
			pq.Support = append(pq.Support, module)
		}

		modules := make([]bundle.ModuleFile, len(pq.Support))

		for j := range pq.Support {
			fileName := o.getSupportModuleFilename(usedFilenames, pq.Support[j], i, j)
			modules[j] = bundle.ModuleFile{
				URL:    fileName,
				Path:   fileName,
				Parsed: pq.Support[j],
			}
		}

		o.bundle.Modules = o.merge(o.bundle.Modules, modules)
	}

	slices.SortFunc(o.bundle.Modules, func(a, b bundle.ModuleFile) int {
		return strings.Compare(a.URL, b.URL)
	})

	// NOTE(tsandall): prune out rules and data that are not referenced in the bundle
	// in the future.
	o.bundle.Manifest.AddRoot(o.nsprefix)
	o.bundle.Manifest.Revision = ""

	return nil
}

func (o *optimizer) Bundle() *bundle.Bundle {
	return o.bundle
}

func (o *optimizer) findRequiredDocuments(ref *ast.Term, unknowns []*ast.Term) []string {
	keep := map[string]*ast.Location{}
	deps := map[*ast.Rule]struct{}{}

	transitiveDocumentDependents(o.compiler, ref, deps)

	for rule := range deps {
		ast.WalkExprs(rule, func(expr *ast.Expr) bool {
			for _, with := range expr.With {
				// TODO(tsandall): this should be improved to exclude refs that are
				// marked as unknown. Since the build command does not allow users to
				// set unknowns, we can hardcode to assume 'input'.
				if !with.Target.Value.(ast.Ref).HasPrefix(ast.InputRootRef) {
					keep[with.Target.String()] = with.Target.Location
				}
			}
			return false
		})
	}

	// Under aggressive inlining (-O=2, shallow == false), partial evaluation evaluates
	// each rule definition independently and does not check for runtime conflicts across
	// definitions or iterations. Keep rulesets that can produce conflicting values and
	// depend on unknowns out of inlining so support rules preserve runtime conflict checks.
	if !o.shallow {
		unknownRefs := make([]ast.Ref, 0, len(unknowns))
		for _, u := range unknowns {
			if r, ok := u.Value.(ast.Ref); ok {
				unknownRefs = append(unknownRefs, r)
			}
		}
		unknownSet := newRefSet(unknownRefs...)
		unknownMemo := map[*ast.Rule]bool{}
		checkedPaths := map[string]struct{}{}

		reachable := map[*ast.Rule]struct{}{}
		transitiveDocumentDependencies(o.compiler, ref, reachable)

		for rule := range reachable {
			if rule.Default || len(rule.Head.Args) > 0 || rule.Head.DocKind() == ast.PartialSetDoc {
				continue
			}

			rulePath := rule.Ref().GroundPrefix()
			pathKey := rulePath.String()
			if _, ok := checkedPaths[pathKey]; ok {
				continue
			}
			checkedPaths[pathKey] = struct{}{}

			siblings := nonDefaultValueRules(o.compiler.GetRules(rulePath))
			if !rulesCanConflict(siblings) || !o.rulesetDependsOnUnknown(siblings, unknownSet, unknownMemo) {
				continue
			}

			disablePath := shortestRulePath(siblings, rulePath)
			disableKey := disablePath.String()
			if _, exists := keep[disableKey]; !exists {
				keep[disableKey] = rule.Loc()
			}
		}
	}

	result := util.KeysSorted(keep)

	for _, k := range result {
		o.debug.Printf("%s: disables inlining of %v", keep[k], k)
	}

	return result
}

func nonDefaultValueRules(rules []*ast.Rule) []*ast.Rule {
	var out []*ast.Rule
	for _, r := range rules {
		if r.Default || len(r.Head.Args) > 0 || r.Head.DocKind() == ast.PartialSetDoc {
			continue
		}
		out = append(out, r)
	}
	return out
}

func shortestRulePath(rules []*ast.Rule, fallback ast.Ref) ast.Ref {
	best := fallback
	for _, r := range rules {
		p := r.Ref().GroundPrefix()
		if len(p) < len(best) {
			best = p
		}
	}
	return best
}

// rulesCanConflict reports whether evaluating the given non-default value rules
// can produce conflicting outputs for the same document or object key.
func rulesCanConflict(rules []*ast.Rule) bool {
	if len(rules) == 0 {
		return false
	}
	if len(rules) == 1 {
		return singleRuleCanConflict(rules[0])
	}
	for i := range rules {
		if singleRuleCanConflict(rules[i]) {
			return true
		}
		for j := i + 1; j < len(rules); j++ {
			if refsMayOverlap(rules[i].Ref(), rules[j].Ref()) && ruleHeadValuesMayDisagree(rules[i], rules[j]) {
				return true
			}
		}
	}
	return false
}

// singleRuleCanConflict reports whether a single rule (or any branch in its else chain)
// has a non-ground head value and iterates over a collection (via membership calls,
// wildcard ref operands, or unbound ref-index variables), which can produce multiple
// conflicting values for the same document or object key.
func singleRuleCanConflict(r *ast.Rule) bool {
	for cur := r; cur != nil; cur = cur.Else {
		if cur.Head.Value == nil || cur.Head.Value.IsGround() {
			continue
		}
		if ruleBranchIterates(cur) {
			return true
		}
	}
	return false
}

func ruleBranchIterates(r *ast.Rule) bool {
	bound := ast.NewVarSet()
	for _, expr := range r.Body {
		if expr.Negated {
			continue
		}
		if _, isEvery := expr.Terms.(*ast.Every); isEvery {
			continue
		}
		if expr.IsCall() {
			op := expr.Operator().String()
			if op == ast.Member.Name || op == ast.MemberWithKey.Name {
				return true
			}
		}
		if hasUnboundRefIndex(expr, bound) {
			return true
		}
		collectOuterVars(expr, bound)
	}
	return hasUnboundRefIndex(r.Head, bound)
}

func hasUnboundRefIndex(x any, bound ast.VarSet) bool {
	var iterates bool
	vis := ast.NewGenericVisitor(func(node any) bool {
		if iterates {
			return true
		}
		switch v := node.(type) {
		case *ast.ArrayComprehension, *ast.SetComprehension, *ast.ObjectComprehension, *ast.Every:
			return true
		case ast.Ref:
			for _, term := range v[1:] {
				if vr, ok := term.Value.(ast.Var); ok && (vr.IsWildcard() || !bound.Contains(vr)) {
					iterates = true
					return true
				}
			}
		}
		return false
	})
	vis.Walk(x)
	return iterates
}

func collectOuterVars(x any, bound ast.VarSet) {
	vis := ast.NewGenericVisitor(func(node any) bool {
		switch v := node.(type) {
		case *ast.ArrayComprehension, *ast.SetComprehension, *ast.ObjectComprehension, *ast.Every:
			return true
		case ast.Var:
			if !v.IsWildcard() {
				bound.Add(v)
			}
		}
		return false
	})
	vis.Walk(x)
}

func refsMayOverlap(a, b ast.Ref) bool {
	n := min(len(a), len(b))
	for i := range n {
		if a[i].IsGround() && b[i].IsGround() && !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

func ruleHeadValuesMayDisagree(a, b *ast.Rule) bool {
	valsA := collectRuleHeadValues(a)
	valsB := collectRuleHeadValues(b)
	for _, va := range valsA {
		for _, vb := range valsB {
			if va == nil || vb == nil || !va.IsGround() || !vb.IsGround() || !va.Equal(vb) {
				return true
			}
		}
	}
	return false
}

func collectRuleHeadValues(r *ast.Rule) []*ast.Term {
	var vals []*ast.Term
	for cur := r; cur != nil; cur = cur.Else {
		vals = append(vals, cur.Head.Value)
	}
	return vals
}

func (o *optimizer) rulesetDependsOnUnknown(rules []*ast.Rule, unknownSet *refSet, memo map[*ast.Rule]bool) bool {
	for _, r := range rules {
		if o.ruleDependsOnUnknown(r, unknownSet, memo) {
			return true
		}
	}
	return false
}

func (o *optimizer) ruleDependsOnUnknown(rule *ast.Rule, unknownSet *refSet, memo map[*ast.Rule]bool) bool {
	if dep, ok := memo[rule]; ok {
		return dep
	}
	// Mark false before recursing to guard against unexpected cycles.
	memo[rule] = false

	var found bool
	ast.WalkRefs(rule, func(r ast.Ref) bool {
		prefix := r.ConstantPrefix()
		if unknownSet.ContainsPrefix(prefix) {
			found = true
			return true
		}
		return false
	})
	if found {
		memo[rule] = true
		return true
	}

	for x := range o.compiler.Graph.Dependencies(rule) {
		if other, ok := x.(*ast.Rule); ok && o.ruleDependsOnUnknown(other, unknownSet, memo) {
			memo[rule] = true
			return true
		}
	}
	return false
}

func transitiveDocumentDependencies(compiler *ast.Compiler, ref *ast.Term, deps map[*ast.Rule]struct{}) {
	for _, rule := range compiler.GetRules(ref.Value.(ast.Ref)) {
		transitiveDependencies(compiler, rule, deps)
	}
}

func transitiveDependencies(compiler *ast.Compiler, rule *ast.Rule, deps map[*ast.Rule]struct{}) {
	for x := range compiler.Graph.Dependencies(rule) {
		other := x.(*ast.Rule)
		if _, seen := deps[other]; seen {
			continue
		}
		deps[other] = struct{}{}
		transitiveDependencies(compiler, other, deps)
	}
}

func (o *optimizer) findUnknowns() []*ast.Term {

	// Initialize set of refs representing the bundle roots.
	refs := newRefSet(stringsToRefs(*o.bundle.Manifest.Roots)...)

	// Initialize set of refs for the result (i.e., refs outside the bundle roots.)
	unknowns := newRefSet(ast.InputRootRef)

	// Find data references that are not prefixed by one of the roots.
	for _, module := range o.compiler.Modules {
		ast.WalkRefs(module, func(x ast.Ref) bool {
			prefix := x.ConstantPrefix()
			if !prefix.HasPrefix(ast.DefaultRootRef) {
				return true
			}
			if !refs.ContainsPrefix(prefix) {
				unknowns.AddPrefix(prefix)
			}
			return false
		})
	}

	return unknowns.Sorted()
}

func (o *optimizer) getSupportForEntrypoint(queries []ast.Body, entrypoint *ast.Term, resultsym *ast.Term) *ast.Module {

	path := entrypoint.Value.(ast.Ref)
	name := ast.Var(path[len(path)-1].Value.(ast.String))
	module := &ast.Module{Package: &ast.Package{Path: path[:len(path)-1]}}
	module.SetRegoVersionSpan(ast.RegoVersionSpanOf(o.regoVersion))

	for _, query := range queries {
		// NOTE(tsandall): when the query refers to the original entrypoint, throw it
		// away since this would create a recursive rule--this occurs if the entrypoint
		// cannot be partially evaluated.
		stop := false
		ast.WalkRefs(query, func(x ast.Ref) bool {
			if !stop {
				if x.HasPrefix(path) {
					stop = true
				}
			}
			return stop
		})
		if stop {
			o.debug.Printf("optimizer: entrypoint: %v: discard due to self-reference", entrypoint)
			return nil
		}
		module.Rules = append(module.Rules, &ast.Rule{ // TODO(sr): use RefHead instead?
			Head:   ast.NewHead(name, nil, resultsym),
			Body:   query,
			Module: module,
		})
	}

	return module
}

// merge combines two sets of modules and returns the result. The rules from modules
// in 'b' override rules from modules in 'a'. If all rules in a module in 'a' are overridden
// by rules in modules in 'b' then the module from 'a' is discarded.
// NOTE(sr): This function assumes that `b` is the result of partial eval, and thus does NOT
// contain any rules that genuinely need their ref heads.
func (*optimizer) merge(a, b []bundle.ModuleFile) []bundle.ModuleFile {

	prefixes := ast.NewSet()

	for i := range b {
		// NOTE(tsandall): use a set to memoize the prefix add operation--it's only
		// needed once per rule set and constructing the path for every rule in the
		// module could expensive for PE output (which can contain hundreds of thousands
		// of rules.)
		seen := ast.NewSet()
		for _, rule := range b[i].Parsed.Rules {
			name := ast.NewTerm(rule.Head.Ref())
			if !seen.Contains(name) {
				prefixes.Add(ast.NewTerm(rule.Ref().ConstantPrefix()))
				seen.Add(name)
			}
		}
	}

	for i := range a {

		var keep []*ast.Rule

		// NOTE(tsandall): same as above--memoize keep/discard decision. If multiple
		// entrypoints are provided the dst module may contain a large number of rules.
		seen, discarded := ast.NewSet(), ast.NewSet()
		for _, rule := range a[i].Parsed.Rules {
			refT := ast.NewTerm(rule.Ref())
			switch {
			case seen.Contains(refT):
				keep = append(keep, rule)
				continue
			case discarded.Contains(refT):
				continue
			}

			path := rule.Ref().ConstantPrefix()
			overlap := prefixes.Until(func(x *ast.Term) bool {
				r := x.Value.(ast.Ref)
				return r.HasPrefix(path) || path.HasPrefix(r)
			})
			if overlap {
				discarded.Add(refT)
				continue
			}
			seen.Add(refT)
			keep = append(keep, rule)
		}

		if len(keep) > 0 {
			keepAnnotations, keepComments := pruneAnnotationsAndComments(a[i].Parsed, func(annotation *ast.Annotations) bool {
				return discarded.Contains(ast.NewTerm(annotation.GetTargetPath()))
			})

			a[i].Parsed.Rules = keep
			a[i].Parsed.Annotations = keepAnnotations
			a[i].Parsed.Comments = keepComments
			// Remove the original raw source, we're editing the AST
			// directly, so it won't be in sync anymore.
			a[i].Raw = nil
			b = append(b, a[i])
		}
	}

	return b
}

func (o *optimizer) getSupportModuleFilename(used map[string]int, module *ast.Module, entrypointIndex int, supportIndex int) string {

	fileName, err := module.Package.Path.Ptr()

	if err == nil && safePathPattern.MatchString(fileName) {
		fileName = o.outputprefix + "/" + fileName
		uniqueFileName := fileName + ".rego"
		if c := used[fileName]; c > 0 {
			uniqueFileName = fmt.Sprintf("%s.%d.rego", fileName, c)
		}
		used[fileName]++
		// Bundle module URLs have a leading slash, so compare normalized names.
		for o.moduleExists(uniqueFileName) {
			uniqueFileName = fmt.Sprintf("%s.%d.rego", fileName, used[fileName])
			used[fileName]++
		}
		return uniqueFileName
	}

	return fmt.Sprintf("%v/%v/%v/%v.rego", o.outputprefix, o.nsprefix, entrypointIndex, supportIndex)
}

func (o *optimizer) moduleExists(name string) bool {
	name = path.Clean("/" + name)
	return slices.ContainsFunc(o.bundle.Modules, func(mf bundle.ModuleFile) bool {
		return path.Clean("/"+mf.URL) == name
	})
}

var safePathPattern = regexp.MustCompile(`^[\w-_/]+$`)

// compile compiles b's modules. Only a compiler something evaluates with needs
// evalMode ast.EvalModeTopdown: checking and planning build no indices.
func compile(c *ast.Capabilities, b *bundle.Bundle, dbg debug.Debug, enablePrintStatements bool, evalMode ast.CompilerEvalMode) (*ast.Compiler, error) {

	modules := map[string]*ast.Module{}
	seen := map[string]struct{}{}

	for _, mf := range b.Modules {
		normalized := path.Clean("/" + mf.URL)
		if _, ok := seen[normalized]; ok {
			return nil, fmt.Errorf("duplicate module URL: %s", mf.URL)
		}
		seen[normalized] = struct{}{}

		modules[mf.URL] = mf.Parsed
	}

	compiler := ast.NewCompiler().
		WithCapabilities(c).
		WithDebug(dbg.Writer()).
		WithEnablePrintStatements(enablePrintStatements).
		WithEvalMode(evalMode)
	compiler.Compile(modules)

	if compiler.Failed() {
		return nil, compiler.Errors
	}

	if dbg.Writer() != io.Discard {
		if minVersion, ok := compiler.Required.MinimumCompatibleVersion(); !ok {
			dbg.Printf("could not determine minimum compatible version!")
		} else {
			dbg.Printf("minimum compatible version: %v", minVersion)
		}
	}

	return compiler, nil
}

func transitiveDocumentDependents(compiler *ast.Compiler, ref *ast.Term, deps map[*ast.Rule]struct{}) {
	for _, rule := range compiler.GetRules(ref.Value.(ast.Ref)) {
		transitiveDependents(compiler, rule, deps)
	}
}

func transitiveDependents(compiler *ast.Compiler, rule *ast.Rule, deps map[*ast.Rule]struct{}) {
	for x := range compiler.Graph.Dependents(rule) {
		other := x.(*ast.Rule)
		deps[other] = struct{}{}
		transitiveDependents(compiler, other, deps)
	}
}

type orderedStringSet []string

func (ss orderedStringSet) Append(s ...string) orderedStringSet {
	for _, x := range s {
		if !slices.Contains(ss, x) {
			ss = append(ss, x)
		}
	}
	return ss
}

func (ss orderedStringSet) Contains(s string) bool {
	return slices.Contains(ss, s)
}

func stringsToRefs(x []string) []ast.Ref {
	result := make([]ast.Ref, len(x))
	for i := range result {
		result[i] = storage.MustParsePath("/" + x[i]).Ref(ast.DefaultRootDocument)
	}
	return result
}

type refSet struct {
	s []ast.Ref
}

func newRefSet(x ...ast.Ref) *refSet {
	result := &refSet{}
	for i := range x {
		result.AddPrefix(x[i])
	}
	return result
}

// ContainsPrefix returns true if r is prefixed by any of the existing refs in the set.
func (rs *refSet) ContainsPrefix(r ast.Ref) bool {
	return slices.ContainsFunc(rs.s, r.HasPrefix)
}

// AddPrefix inserts r into the set if r is not prefixed by any existing
// refs in the set. If any existing refs are prefixed by r, those existing
// refs are removed.
func (rs *refSet) AddPrefix(r ast.Ref) {
	if rs.ContainsPrefix(r) {
		return
	}
	cpy := []ast.Ref{r}
	for i := range rs.s {
		if !rs.s[i].HasPrefix(r) {
			cpy = append(cpy, rs.s[i])
		}
	}
	rs.s = cpy
}

// Sorted returns a sorted slice of terms for refs in the set.
func (rs *refSet) Sorted() []*ast.Term {
	terms := make([]*ast.Term, len(rs.s))
	for i := range rs.s {
		terms[i] = ast.NewTerm(rs.s[i])
	}
	return util.SortedFunc(terms, ast.TermValueCompare)
}
