---
title: Security
---

This document provides guidelines for deploying OPA inside untrusted
environments. You should read this document if you are deploying OPA as a
service.

Securing the API involves configuring OPA to use TLS, authentication, and
authorization so that:

- Traffic between OPA and clients is encrypted.
- Clients verify the OPA API endpoint identity.
- OPA verifies client identities.
- Clients are only granted access to specific APIs or sections of [The `data` Document](./philosophy/#the-opa-document-model).

## TLS and HTTPS

HTTPS is configured by specifying TLS credentials via command line flags at
startup:

- `--tls-cert-file=<path>` specifies the path of the file containing the TLS certificate.
- `--tls-private-key-file=<path>` specifies the path of the file containing the TLS private key.

OPA will exit immediately with a non-zero status code if only one of these flags
is specified.

The server can track the certificate and key files' contents, and reload them if necessary:

- `--tls-cert-refresh-period=<duration>` specifies how often OPA should check the TLS certificate and
  private key file for changes (defaults to 0s, disabling periodic refresh). This argument accepts
  any duration, such as "30s", "5m" or "24h".

Note that for using TLS-based authentication, a CA cert file can be provided:

- `--tls-ca-cert-file=<path>` specifies the path of the file containing the CA cert.

If provided, it will be used to validate clients' TLS certificates when using TLS
authentication (see below).

By default, OPA ignores insecure HTTP connections when TLS is enabled. To allow
insecure HTTP connections in addition to HTTPS connections, provide another
listening address with `--addr`. For example:

```bash
opa run --server \
  --log-level debug \
  --tls-cert-file public.crt \
  --tls-private-key-file private.key \
  --addr https://0.0.0.0:8181 \
  --addr http://localhost:8282
```

### 1. Generate the TLS credentials for OPA (Example)

```bash
openssl genrsa -out private.key 2048
openssl req -new -x509 -sha256 -key private.key -out public.crt -days 1
```

> A self-signed certificate has been generated for example purposes here. DO NOT
> rely on self-signed certificates outside of development without understanding
> the risks.

### 2. Start OPA with TLS enabled

```bash
opa run --server --log-level debug \
    --tls-cert-file public.crt \
    --tls-private-key-file private.key
```

### 3. Try to access the API with HTTP

```bash
curl http://localhost:8181/v1/data
```

### 4. Access the API with HTTPS

```bash
curl -k https://localhost:8181/v1/data
```

:::info
cURL's `-k/--insecure` flag is required because a self-signed certificate is used.
:::

## Interface Binding

OPA can be configured to listen on specific interfaces using the `--addr` flag. For example:

```bash
opa run --server \
  --log-level debug \
  --addr 0.0.0.0:8181 \
```

By default, OPA binds to `localhost`, which prevents the OPA server from being exposed to services running outside of the same machine.

In situations where OPA is not intended to be exposed to remote services, it is recommended to bind OPA to the localhost interface, which only allows connections from the same machine. If it is necessary to expose OPA to remote services, ensure to follow the security recommendations on this page, such as requiring authentication.

## Locked-down Server (Experimental) {#locked-down-server}

`opa serve` starts OPA as a server, like `opa run --server`, but turns off the
features below unless they are enabled with a flag. Use it when the clients that
can reach OPA should only ask it for policy decisions. The command is
experimental, so its flags and defaults may change in a future release.

| Feature                                                                                                  | When turned off                                 | Flag to enable              |
| -------------------------------------------------------------------------------------------------------- | ----------------------------------------------- | --------------------------- |
| [Policy API](./rest-api#policy-api)                                                                      | `403` on `/v1/policies`                         | `--enable-policy-api`       |
| Writes through the [Data API](./rest-api#data-api)                                                       | `403` on `PUT`, `PATCH` and `DELETE` `/v1/data` | `--enable-data-write-api`   |
| Ad-hoc queries through the [Query API](./rest-api#query-api)                                             | `403` on `/v1/query`                            | `--enable-query-api`        |
| Partial evaluation of ad-hoc queries through [`POST /v1/compile`](./rest-api#partially-evaluate-a-query) | `403`                                           | `--enable-partial-eval-api` |
| [Config API](./rest-api#config-api)                                                                      | `403` on `/v1/config`                           | `--enable-config-api`       |
| [Status API](./rest-api#status-api)                                                                      | `403` on `/v1/status`                           | `--enable-status-api`       |
| The `explain`, `instrument`, `metrics` and `provenance` query parameters                                 | `400`                                           | `--enable-debug-params`     |
| [Version check](./privacy) against GitHub releases                                                       | not sent                                        | `--enable-version-check`    |

The `/metrics` endpoint is only served on the
[diagnostic listener](#secure-health-and-monitoring) (`--diagnostic-addr`),
`GET /` responds with a `403` instead of OPA's version and build information,
and `--v0-compatible` does not change the default listening address from
`localhost:8181`.

These features can only be turned on with command-line flags or the matching
`OPA_SERVE_*` environment variables, so a configuration file or a
[discovery](./management-discovery) bundle cannot enable them.

`POST /v1/compile` can evaluate the same queries as the Query API, including
calls to `opa.runtime`, which returns OPA's environment variables, when the
request sets the `nondeterministicBuiltins` option.

Turning them off does not replace authentication and authorization: anyone who
can reach OPA can still ask for any policy decision and read any document
through `GET /v1/data`.

## Authentication and Authorization

This section shows how to configure OPA to authenticate and authorize client
requests. Client-side authentication of the OPA API endpoint should be handled
with TLS.

Authentication and authorization allow OPA to:

- Verify client identities.
- Control client access to APIs and data.

Both are configured via command line flags:

- `--authentication=<scheme>` specifies the authentication scheme to use.
- `--authorization=<scheme>` specifies the authorization scheme to use.

By default, OPA does not perform authentication or authorization and these flags
default to `off`.

For authentication, OPA supports:

- [Bearer tokens](./rest-api#bearer-tokens): Bearer tokens are enabled by
  starting OPA with `--authentication=token`. When the `token` authentication
  mode is enabled, OPA will extract the Bearer token from incoming API requests
  and provide to the authorization handler. When you use the `token`
  authentication, you must configure an authorization policy that checks the
  tokens. If the client does not supply a Bearer token, the `input.identity`
  value will be undefined when the authorization policy is evaluated.
- Client TLS certificates: Client TLS authentication is enabled by starting
  OPA with `--authentication=tls`. When this authentication mode is enabled,
  OPA will require all clients to provide a client certificate. It is verified
  against the CA certificate(s) provided via `--tls-ca-cert-file`. Upon successful
  verification, the `input.identity` value is set to the TLS certificate's
  subject.

  Note that TLS authentication does not disable non-HTTPS listeners. To ensure
  that all your communication is secured, it should be paired with an
  authorization policy (see below) that at least requires the client identity
  (`input.identity`) to _be set_.

For authorization, OPA relies on policy written in Rego. Authorization is
enabled by starting OPA with `--authorization=basic`.

When the `basic` authorization scheme is enabled, a minimal authorization policy
must be provided on startup. The authorization policy must be structured as follows:

```rego
# The "system" namespace is reserved for internal use
# by OPA. Authorization policy must be defined under
# system.authz as follows:
package system.authz

default allow := false # Reject requests by default.

allow if {
    # Logic to authorize request goes here.
}
```

When OPA receives a request, it executes a query against the document defined
`data.system.authz.allow`. The implementation of the policy may span multiple
packages however it is recommended that administrators keep the policy under the
`system` namespace.

If the document produced by the `allow` rule is `true`, the request is
processed normally. If the document is undefined or **not** `true`, the
request is rejected immediately. The count of requests rejected by an OPA instance
are surfaced via the performance metrics in the [Status](./management-status) information.

OPA provides the following `input` document when executing the authorization
policy. Since the schema for the `input` document is known to OPA, it performs automatic type checking of this document
and reports any errors resulting from the schema check. The check covers the rules in the package holding the
authorization decision (`system.authz` by default) and any of its sub-packages, so helper rules shared with ordinary
policies — which see a different `input` document — are left out. The `--skip-known-schema-check` flag can be passed to
`opa run` to disable automatic type checking of this `input` document.

<!-- TODO(sr): check if "jsonc" looks alright on netlify -->

```jsonc
{
    # Identity value established by authentication scheme.
    # When Bearer tokens are used, the identity is
    # set to the Bearer token value.
    # When TLS client certificates are used, the identity
    # is set to the certificate subject RDNSequence.
    # E.g. "OU=opa-client-01,O=Example"
    # Note: client certificate data is available in the
    # 'client_certificates' key.
    "identity": "",

    # Client certificates provided by the client when calling OPA
    # over an mTLS connection. Represented in input as a list of
    # Go x509.Certificate objects marshalled as JSON.
    "client_certificates": [],

    # One of {"GET", "POST", "PUT", "PATCH", "DELETE"}.
    "method": "",

    # URL path represented as an array.
    # For example: /v1/data/exempli-gratia
    # is represented as ["v1", "data", "exampli-gratia"]
    # Path segments are split the same way as the API that serves the
    # request: an encoded slash (%2F) stays inside a segment, so
    # /v1/data/a%2Fb is represented as ["v1", "data", "a/b"]. The
    # exceptions are /v1/policies and /v1/compile, which treat an encoded
    # slash as a separator, so /v1/compile/a%2Fb is represented as
    # ["v1", "compile", "a", "b"].
    "path": [...],

    # URL parameters represented as an object of string arrays.
    # For example: metrics&explain=true is represented as
    # {"metrics": [""], "explain": ["true"]}
    "params": {"...": ...},

    # Request headers represented as an object of string arrays.
    #
    # Example Request Headers:
    #
    #   host: acmecorp.com
    #   x-custom: secretvalue
    #
    # Example input.headers Value:
    #
    #   {"Host": ["acmecorp.com"], "X-Custom": ["mysecret"]}
    #
    # Example header check:
    #
    #   input.headers["X-Custom"][_] == "mysecret"
    #
    # Header keys follow canonical MIME form. The first character and any
    # characters following a hyphen are uppercase. The rest are lowercase.
    # If the header key contains space or invalid header field bytes,
    # no conversion is performed.
    "headers": {"...": [...]},

    # Request message body if present for applicable APIs.
    #
    # Example Request:
    #
    #   POST v1/data HTTP/1.1
    #   Content-Type: application/json
    #
    #   {"input": {"action": "trade", "stock": "ACME"}}
    #
    # Example input.body Value:
    #
    #   {"input": {"action": "trade", "stock": "ACME"}}
    #
    # Example body check:
    #
    #   input.body.input.stock == "ACME"
    #
    # The 'body' field is provided for the following APIs:
    #
    #   * POST v1/data
    #   * POST v0/data
    #   * POST v1/compile and v1/compile/<path>
    #   * POST v1/query
    #   * POST /
    "body": ...,
}
```

The body is the request as the API receives it. For `POST /v1/compile/<path>`,
that means policies can restrict the request's `options`, for example
`input.body.options.maskRule`. The values are what the client sent: a relative
`maskRule` is resolved against the package of `<path>` only after authorization,
and an omitted one falls back to the policy's annotations.

Restricting `/v1/data/<path>` does not restrict the Query and Compile APIs, which
can evaluate any document. Authorization policies should allow those endpoints
only where needed. For `GET /v1/query` the query text is in `input.params.q`,
and for `POST` it is in `input.body.query`. Query text is Rego, so compare it
for equality rather than matching parts of it.

At a minimum, the authorization policy should grant access to a special root
identity:

```rego
package system.authz

default allow := false          # Reject requests by default.

allow if {                      # Allow request if...
    "secret" == input.identity  # Identity is the secret root key.
}
```

When OPA is configured with this minimal authorization policy, requests without
authentication are rejected:

```http
GET /v1/policies HTTP/1.1
```

Response:

```http
HTTP/1.1 401 Unauthorized
Content-Type: application/json
```

```json
{
  "code": "unauthorized",
  "message": "request rejected by administrative policy"
}
```

However, if Bearer token authentication is enabled and the request includes the
secret from above, the request is allowed:

```http
GET /v1/policies HTTP/1.1
Authorization: Bearer secret
```

Response:

```http
HTTP/1.1 200 OK
Content-Type: application/json
```

Besides boolean responses, authorization policies can change the message included
in the deny response. To do that, policy decisions must yield an object response as
follows:

```rego
package system.authz

default allow := {
    "allowed": false,
    "reason": "unauthorized resource access",
}

allow := {"allowed": true} if { # Allow request if...
    "secret" == input.identity # identity is the secret root key.
}

allow := {"allowed": false, "reason": reason} if {
    not input.identity
    reason := "no identity provided"
}
```

### Token-based Authentication Example

When Bearer tokens are used for authentication, the policy should at minimum
validate the identity:

```rego
package system.authz

# Tokens may defined in policy or pushed into OPA as data.
tokens := {
    "my-secret-token-foo": {
        "roles": ["admin"]
    },
    "my-secret-token-bar": {
        "roles": ["service-1"]
    },
    "my-secret-token-baz": {
        "roles": ["service-2", "service-3"]
    }
}

default allow := false          # Reject requests by default.

allow if {                      # Allow request if...
    input.identity == "secret"  # Identity is the secret root key.
}

allow if {                      # Allow request if...
    tokens[input.identity]      # Identity exists in "tokens".
}
```

To complete this example, the policy could further restrict tokens to specific
documents:

```rego
package system.authz

# Rights may be defined in policy or pushed into OPA as data.
rights := {
    "admin": {
        "path": "*"
    },
    "service-1": {
        "path": ["v1", "data", "exempli", "gratia"]
    },
    "service-2": {
        "path": ["v1", "data", "par", "example"]
    }
}

# Tokens may be defined in policy or pushed into OPA as data.
tokens := {
    "my-secret-token-foo": {
        "roles": ["admin"]
    },
    "my-secret-token-bar": {
        "roles": ["service-1"]
    },
    "my-secret-token-baz": {
        "roles": ["service-2", "service-3"]
    }
}

default allow := false               # Reject requests by default.

allow if { # Allow request if...
    some right
    identity_rights[right]           # Rights for identity exist, and...
    right.path == "*"                # Right.path is '*'.
}

allow if { # Allow request if...
    some right
    identity_rights[right]           # Rights for identity exist, and...
    right.path == input.path         # Right.path matches input.path.
}

identity_rights contains right if {  # Right is in the identity_rights set if...
    token := tokens[input.identity]  # Token exists for identity, and...
    role := token.roles[_]           # Token has a role, and...
    right := rights[role]            # Role has rights defined.
}
```

### Restricting Explanations

The `explain` parameter returns a trace of the evaluation (see
[Explanations](./rest-api#explanations)). Traces can contain any value the
policy used, such as `input`, documents under `data`, `http.send` responses, and
the result of `opa.runtime()`, which includes OPA's environment variables. They
also contain values computed from those, like hashes or substrings, so hiding
individual values does not keep them private. You should only allow
explanations for clients that may see all of this data.

The policy below extends the token example to allow explanations only for the
`admin` role. When `explain` is repeated in a request, OPA uses the first value
it recognizes, so the policy checks every value instead of only the first.

```rego
package system.authz

# Tokens may be defined in policy or pushed into OPA as data.
tokens := {
    "my-secret-token-foo": {
        "roles": ["admin"]
    },
    "my-secret-token-bar": {
        "roles": ["service-1"]
    }
}

default allow := false                       # Reject requests by default.

allow if {                                   # Allow request if...
    "admin" in tokens[input.identity].roles  # Identity has the admin role.
}

allow if {                                   # Allow request if...
    tokens[input.identity]                   # Identity exists in "tokens", and...
    not explain_requested                    # No explanation was requested.
}

explain_requested if {                       # Explanation requested if...
    some mode in input.params.explain        # Any "explain" value...
    mode != "off"                            # Is not "off".
}
```

### TLS-based Authentication Example

To set up authentication based on mutual TLS, three certificates are needed:

1. the CA cert (self-signed),
2. the server cert (signed by the CA), and
3. the client cert (signed by the CA).

`openssl` is used to create the example certificates and keys in this demo. In production, creation of certificates
and keys should be handled by an automated process out of scope for this tutorial.

Note that an extra client cert (client-2) is also created. While this certificate is signed by the same CA, its identity
is different. This cert demonstrates the authorization policy in action.

```bash
# CA
openssl ecparam -out ca-key.pem -name prime256v1 -genkey
openssl req -x509 -new -nodes -key ca-key.pem -days 30 -out ca.pem -subj "/CN=my-ca"

# client 1
cat <<EOF >req.cnf
[req]
req_extensions = v3_req
distinguished_name = req_distinguished_name

[req_distinguished_name]

[v3_req]
basicConstraints = CA:FALSE
subjectAltName = @alt_names

[alt_names]
URI.1 = spiffe://example.com/client-1
EOF
openssl ecparam -out client-key-1.pem -name prime256v1 -genkey
openssl req -new -key client-key-1.pem -out csr.pem -subj "/CN=client-1" -config req.cnf
openssl x509 -req -in csr.pem -CA ca.pem -CAkey ca-key.pem -CAcreateserial -out client-cert-1.pem -days 10 -extensions v3_req -extfile req.cnf -sha256

# client 2
cat <<EOF >req.cnf
[req]
req_extensions = v3_req
distinguished_name = req_distinguished_name

[req_distinguished_name]

[v3_req]
basicConstraints = CA:FALSE
subjectAltName = @alt_names

[alt_names]
URI.1 = spiffe://example.com/client-2
EOF
openssl ecparam -out client-key-2.pem -name prime256v1 -genkey
openssl req -new -key client-key-2.pem -out csr.pem -subj "/CN=client-2" -config req.cnf
openssl x509 -req -in csr.pem -CA ca.pem -CAkey ca-key.pem -CAcreateserial -out client-cert-2.pem -days 10 -extensions v3_req -extfile req.cnf -sha256

# create server cert with IP and DNS SANs
cat <<EOF >req.cnf
[req]
req_extensions = v3_req
distinguished_name = req_distinguished_name

[req_distinguished_name]

[v3_req]
basicConstraints = CA:FALSE
keyUsage = nonRepudiation, digitalSignature, keyEncipherment
subjectAltName = @alt_names

[alt_names]
DNS.1 = opa.example.com
IP.1 = 127.0.0.1
URI.1 = spiffe://example.com/server
EOF
openssl ecparam -out server-key.pem -name prime256v1 -genkey
openssl req -new -key server-key.pem -out csr.pem -subj "/CN=server" -config req.cnf
openssl x509 -req -in csr.pem -CA ca.pem -CAkey ca-key.pem -CAcreateserial -out server-cert.pem -days 10 -extensions v3_req -extfile req.cnf -sha256
```

An example authorization policy file, `check.rego`, is also created. This example `system.authz` policy will check
the certificate ID against a list of allowed paths as defined in a simple Access Control List.

:::danger
When choosing messages to return to unauthorized clients in `system.authz` policies, be careful not to expose sensitive
information such as which paths are allowed.
:::

```rego
package system.authz

id_uri := input.client_certificates[0].URIs[0]
id_string := sprintf("%s://%s%s", [id_uri.Scheme, id_uri.Host, id_uri.Path])

# client_acl represents an access control list and may defined in policy or pushed into OPA as data changes.
client_acl := {
    "spiffe://example.com/client-1": [["v1", "data"]],
    "spiffe://example.com/client-2": [],
}

default allow := {"allowed": false, "reason": "Access denied: unknown caller"}

allow := {"allowed": true} if {
    input.path in client_acl[id_string]
} else := {
    "allowed": false,
    "reason": sprintf("%s is not allowed to call /%s", [
        id_string,
        concat("/", input.path),
    ]),
}
```

Start the server with `-authentication=tls` and the
certificate-related parameters:

```console
$ opa run -s \
  --tls-cert-file server-cert.pem \
  --tls-private-key-file server-key.pem \
  --tls-ca-cert-file ca.pem \
  --authentication=tls \
  --authorization=basic \
  -a https://127.0.0.1:8181 \
  check.rego
{"addrs":["https://127.0.0.1:8181"],"diagnostic-addrs":[],"level":"info","msg":"Initializing server.","time":"2023-01-04T10:31:12Z"}
```

Use `curl` to validate the TLS-based authentication setup:

First, use the client certificate that was signed by the CA, with a subject
matching the authorization policy:

```console
$ curl --key client-key-1.pem \
  --cert client-cert-1.pem \
  --cacert ca.pem \
  --resolve opa.example.com:8181:127.0.0.1 \
  https://opa.example.com:8181/v1/data
{"result":{}}
```

Note that the CA cert is passed to curl -- this is done to have curl accept
the server's certificate, which has been signed by the CA cert.

Since an IP SAN is configured, `curl https://127.0.0.1:8181/v1/data`
also works directly. The remaining examples use this shorter form to stay focused.

Using a valid certificate whose subject will be declined by the authorization
policy:

```console
$ curl --key client-key-2.pem \
  --cert client-cert-2.pem \
  --cacert ca.pem \
  https://127.0.0.1:8181/v1/data
{
  "code": "unauthorized",
  "message": "spiffe://example.com/client-2 is not allowed to call /v1/data"
}
```

Finally, query without a client certificate:

```console
$ curl --cacert ca.pem https://127.0.0.1:8181/v1/data
curl: (56) LibreSSL SSL_read: error:1404C412:SSL routines:ST_OK:sslv3 alert bad certificate, errno 0
```

As you can see, TLS-based authentication disallows these request before even invoking the `system.authz` policy.

### Policy API access

A client that may write policies through the [Policy API](./rest-api#policy-api)
can define rules in any package that is not owned by a bundle. Granting
`PUT /v1/policies/<id>` is therefore effectively an admin grant, whatever the
policy id: the id is unrelated to the package, and the policy decides nothing
about what the module defines.

To limit this:

- The Policy API rejects the `system` packages by default (`system.authz`,
  `system.log`, `system.main`, ...), so a policy writer cannot replace the
  authorization policy or decision log masking. See
  [`server.apis.policy`](./configuration#policy-api-protected-packages).
- Packages the authorization policy imports or queries (for example
  `data.roles.admins`) are **not** covered by the default. Add them to
  `protected_packages`, or cover them with
  [bundle roots](./management-bundles): the Policy API rejects writes to paths
  owned by a bundle.
- Do not disable protection (`protected_packages: []`) or leave `system` out of
  it unless every client able to write policies is trusted with authorization
  itself.
- Don't store secrets in policy source or rule values. The default hides
  policy source of `system` from the Policy API, but evaluated `data.system.*`
  values stay readable through the Data, Query and Compile APIs.

## Secure Health and Monitoring

Often OPA is deployed locally to the host where the client resides (side-car or
similar model). In these deployments it is ideal to only expose the API via
`localhost` to prevent any remote clients from reaching OPA at all. The downside
to this approach is that it blocks remote monitoring systems that require access
to `/health` or `/metrics`.

The solution is to configure OPA with a separate diagnostic listener by
providing the `--diagnostic-addr` flag, for example:

```
$ opa run \
  -s \
  --addr localhost:8181 \
  --diagnostic-addr :8282
```

The configuration above would expose only `/health` and `/metrics` API's on port
`8282` while keeping the normal REST API bound to `localhost:8181`.

> When the diagnostic listener is enabled, the `/metrics` and `/health` APIs will
> still be exposed on the normal listener. With `opa serve`, `/metrics` is only
> exposed on the diagnostic listener.

## Hardened Configuration Example

You can run a hardened OPA deployment with minimal configuration. There are a
few things to keep in mind:

- Limit API access to host-local clients executing policy queries.
- Configure TLS (for localhost TCP) or a UNIX domain socket.
- Do not pass credentials as command-line arguments.
- Run OPA as a non-root user ideally inside it's own account.

With OPA configured to fetch policies using the [Bundles](./management-bundles) feature
you can configure OPA with a restrictive authorization policy that only grants
clients access to the default policy decision, i.e., `POST /`:

```rego
package system.authz

# Deny access by default.
default allow := false

# Allow anonymous access to the default policy decision.
allow if {
    input.method == "POST"
    input.path == [""]
}
```

The example below uses [`opa serve`](#locked-down-server), so the APIs for
managing policies and data and for ad-hoc queries are off, and shows flags that
tell OPA to:

- Authorize all API requests (`--authorization=basic`)
- Listen on localhost for HTTPS (not HTTP!) connections (`--addr`, `--tls-cert-file`, `--tls-private-key-file`)
- Download bundles from a remote HTTPS endpoint (`--set` flags and `--set-file` flag)

```bash
opa serve \
    --authorization=basic \
    --addr=https://localhost:8181 \
    --tls-cert-file=/var/tmp/server.crt \
    --tls-private-key-file=/var/tmp/server.key \
    --set=bundles.authz.service=default \
    --set=bundles.authz.resource=myapp_authz_bundle \
    --set=services.default.url=https://control.acmecorp.com \
    --set-file=services.default.credentials.bearer.token=/var/tmp/secret-bearer-token
```

> The `/var/tmp/secret-bearer-token` will store the credential in plaintext. You
> should make sure that file permission(s) are setup to limit access.
