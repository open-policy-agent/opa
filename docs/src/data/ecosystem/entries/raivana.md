---
title: Raivana
subtitle: Compiles plain-English access policy to Rego and audits AI agent and non-human identity access
labels:
  category: tooling
  layer: application
inventors:
- independent
code:
- https://github.com/michaelcgood/raivana
blogs:
- https://www.michaelcgood.com/research/mcp-deterministic-guardrails/
tutorials:
- https://michaelcgood.github.io/raivana/opa/
docs_features:
  policy-testing:
    note: |
      `raivana verify` runs generated Rego through `opa eval` on random
      requests and compares each decision with Raivana's own decision point.
---

Raivana is an Apache-2.0 Python tool that compiles plain-English access policy to Rego and Cedar with an offline rules engine. The generated Rego returns a decision and the IDs of the rules that produced it.

`raivana audit` checks the access held by MCP servers, AI agents and service accounts. It writes a Rego deny rule for high and critical findings and evaluates it with OPA when the `opa` CLI is installed.

Raivana also has a guard that checks agent tool calls against a compiled policy before they run. With OPA installed, the guard cross-checks each decision and refuses the call if the engines disagree.
