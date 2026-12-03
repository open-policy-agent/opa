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
      Evaluates Rego in-process with the Rego API. `http.send` and the other
      network built-ins are removed from the capabilities.
---

An MCP server for agents that need an authorization decision. It evaluates Rego in-process, or calls an OpenID AuthZEN PDP such as OPA-AuthZEN.
