---
title: Paymos
subtitle: Rego v1 policy pack for Paymos webhook verification, HMAC-SHA256 request auth, and payment guardrails
labels:
  category: tooling
  layer: application
code:
  - https://github.com/Paymos-labs/opa-paymos
tutorials:
  - https://paymos.io/docs/webhooks/verify
docs_features:
  policy-testing:
    note: |
      Verifies `X-Webhook-Signature` HMAC-SHA256 payloads (including dual-`v1=` rotation), API request signing,
      and canonical invoice and withdrawal guardrails against 20 cryptographic conformance vectors with `opa test`
      and Regal.
  opa-bundles:
    note: |
      Builds as a self-contained OPA bundle (`opa build -b policies`) covering 45 ISO 4217 fiat currencies,
      4 stablecoins (`USDT`, `USDC`, `USD1`, `DAI`), gold-backed `XAUT`, and deposit/withdrawal network allowlists.
---

[Paymos](https://paymos.io/) is a custodial crypto payment processor for merchants operating on a single API host (`https://api.paymos.io`).

`opa-paymos` provides Apache-2.0 Rego v1 policies that evaluate Paymos webhook signatures ([webhook verification](https://paymos.io/docs/webhooks/verify)), `HMAC-SHA256` request authentication, and `POST /v1/invoices` and `POST /v1/withdrawals` guardrails in OPA without external dependencies. Policies enforce payment versus payout key separation (`pk_*` vs `rk_*`), exact deposit and withdrawal asset-network matrices ([supported currencies](https://paymos.io/docs/supported-currencies)), on-chain withdrawal decimal precision, and replay-window limits.
