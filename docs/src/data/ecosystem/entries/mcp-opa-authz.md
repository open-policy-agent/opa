---
title: mcp-opa-authz
subtitle: MCP server that answers authorization questions with OPA
labels:
  category: tooling
  layer: application
inventors:
- independent
code:
- https://github.com/dyokto/mcp-opa-authz
docs_features:
  go-integration:
    note: |
      Evaluates Rego in-process with OPA's Go API, with `http.send` and
      `opa.runtime()` compiled out because the policy may come from a
      model.
---

An MCP server that gives AI agents authorization answers from policy code instead of a guess. It evaluates Rego in-process with OPA, or asks an OpenID AuthZEN PDP such as OPA-AuthZEN.
