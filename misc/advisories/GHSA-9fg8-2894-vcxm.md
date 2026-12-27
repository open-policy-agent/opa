# Partial evaluation and optimized builds drop authored defined-checks of variables when only used in negation

[GHSA-9fg8-2894-vcxm](https://github.com/open-policy-agent/opa/security/advisories/GHSA-9fg8-2894-vcxm)

## Description

### Summary

**Optimized and partially evaluated policies can allow queries that the original policy rejects: when a variable is bound to a value that may be missing and is then only used in a negated expression (`not`), the optimized policy no longer requires the value to be defined.**

The affected shape is a variable bound to an unknown value (for `opa build -O 2`, a value from `input` or from `data` outside the bundle roots) with `:=` or `=`, which is then used only inside `not`. 
This includes a function whose body negates its argument, as successful function invocation is effectively a presence check on all arguments. When the value is missing, the semantics of the authored and the optimized policy diverge: the authored policy requires the value to be defined, the optimized policy does not. Evaluating the policy without optimization is not affected, and OPA itself is not compromised: the wrong decision is returned to the application relying on it (the CVSS v4 subsequent system).

### Details

Partial evaluation (used by `opa build -O 2`, `opa eval --partial`, the Compile API and data filters, and the Go SDK's `rego.WithPartialEval`) removes intermediate variables from its result. 
In affected policies, a binding declared outside of a negation serves as a presence check on the bound value: a `not` succeeds on an undefined value, so once the binding is removed, the optimized policy no longer requires the value to be defined and its semantics diverge from the authored policy. 
Residuals now keep that requirement explicitly.

For example, given this policy:

```rego
package policy

allow if {
	role := input.user.role   # requires input.user.role to be defined
	not role == "banned"
}
```

`allow` is undefined when `input.user.role` is missing. Optimized with `opa build -O 2` by an affected release (simplified):

```rego
allow if {
	not input.user.role = "banned"   # succeeds when input.user.role is missing
}
```

Optimized by a fixed release:

```rego
allow if {
	not input.user.role = "banned"
	_ = input.user.role              # requires input.user.role to be defined, as the binding did
}
```

The binding `role := input.user.role` was removed and `input.user.role` plugged into the negation, which has no requirement of its own for the value to exist. With input `{}`, the authored policy gives `undefined`, the optimized policy from an affected release gives `true`, and from a fixed release again gives `undefined`.

The results are from an affected release, with `opa build -t rego -O 2 -e policy/allow` and `opa eval`. "Expected" is the result of the same policy without optimization. All policies start with `default allow := false`.

| Policy                                                                                     | Input                          | Expected | Actual  | Correct | Note                                                                                                                                                 |
|--------------------------------------------------------------------------------------------|--------------------------------|----------|---------|---------|------------------------------------------------------------------------------------------------------------------------------------------------------|
| `role := input.user.role`<br>`not role == "banned"`                                        | `{}`                           | `false`  | `true`  | ❌       | binding (assignment) only used under `not`                                                                                                           |
| `role = input.user.role`<br>`not role == "banned"`                                         | `{}`                           | `false`  | `true`  | ❌       | binding (unification) only used under `not`                                                                                                          |
| `role := input.user.role`<br>`not role == "banned"`                                        | `{"user": {"role": "banned"}}` | `false`  | `false` | ✅       | value present                                                                                                                                        |
| `role := input.user.role`<br>`not role == "banned"`                                        | `{"user": {"role": "admin"}}`  | `true`   | `true`  | ✅       | value present                                                                                                                                        |
| `import rego.v2`<br>`role := input.user.role`<br>`not role == "banned"`                    | `{}`                           | `false`  | `true`  | ❌       | the v2 `not` is not a mitigation here                                                                                                                |
| `r := input.user.role`<br>`y := r`<br>`not y == "banned"`                                  | `{}`                           | `false`  | `true`  | ❌       | alias of the value                                                                                                                                   |
| `allow if not denied(input.user)`<br>`denied(user) if user == "alice"`                     | `{}`                           | `false`  | `true`  | ❌       | legacy `not f(<ref>)`: the argument is evaluated before the negation. Policies using `import future.keywords.not`/`import rego.v2` are not affected. |
| `import rego.v2`<br>`allow if not denied(input.user)`<br>`denied(user) if user == "alice"` | `{}`                           | `true`   | `true`  | ✅       | the v2 `not` evaluates the argument inside the negation, so a missing value succeeds by design; compare the legacy row above                         |
| `allow if negated(input.user)`<br>`negated(user) if not user == "alice"`                   | `{}`                           | `false`  | `true`  | ❌       | function whose body negates its argument (arguments serve as a presence checks on function calls)                                                    |

Look-alikes that are not affected:

| Policy                                                                 | Input | Expected | Actual  | Correct | Note                                                                                                     |
|------------------------------------------------------------------------|-------|----------|---------|---------|----------------------------------------------------------------------------------------------------------|
| `allow if not input.user.role == "banned"`                             | `{}`  | `true`   | `true`  | ✅       | no binding; negating a missing value succeeds by design                                                  |
| `role := input.user.role`<br>`role != "x"`<br>`not role == "banned"`   | `{}`  | `false`  | `false` | ✅       | a positive use keeps the presence check; this depends on the shape of the policy and is not a mitigation |
| `role := input.user.role`<br>`z := lower(role)`<br>`not z == "banned"` | `{}`  | `false`  | `false` | ✅       | function calls are positive use; also shape dependent                                                    |

The rows above take the value from `input`. For `opa build -O 2`, `data` outside the bundle roots is unknown as well, and is affected in the same way; data inside the roots is known at build time and evaluated then:

| Policy                                                      | Bundle roots             | Data                                                                   | Expected | Actual  | Correct | Note                                                           |
|-------------------------------------------------------------|--------------------------|------------------------------------------------------------------------|----------|---------|---------|----------------------------------------------------------------|
| `role := data.external.user.role`<br>`not role == "banned"` | `["policy"]`             | `{"external": {"user": {}}}`, given at evaluation time                 | `false`  | `true`  | ❌       | `data.external` is outside the roots, so unknown; role missing |
| `role := data.external.user.role`<br>`not role == "banned"` | `["policy"]`             | `{"external": {"user": {"role": "banned"}}}`, given at evaluation time | `false`  | `false` | ✅       | value present                                                  |
| `role := data.external.user.role`<br>`not role == "banned"` | `["policy", "external"]` | `{"user": {}}`, in the bundle                                          | `false`  | `false` | ✅       | `data.external` is inside the roots: known at build time       |

#### Workarounds

Workarounds for users who cannot upgrade:

- Build without optimization.
- Build with `-O 1` (shallow inlining). All affected rows above give the expected result with `-O 1`.
- A positive use of the value before the `not` (see the look-alike with a positive use) restores the check, but it depends on the shape of the policy and is not a general mitigation.

The v2 `not` (`import future.keywords.not`/`import rego.v2`) prevents the legacy `not f(input.x)` case only. It does not help for bound variables or functions that negate their argument.

In fixed releases, residuals and optimized rules contain an explicit presence check. For data filters this appears as an existence condition (for example `IS NOT NULL`), so filter output changes for policies of this shape.

### Proof of concept

With an affected release.

`policy.rego`:

```rego
package policy

default allow := false

allow if {
	role := input.user.role
	not role == "banned"
}
```

`input.json`:

```json
{}
```

Evaluate the policy without optimization. The role is missing, so the rule is undefined and the default applies:

```shell
$ opa eval -d policy.rego -i input.json -f raw data.policy.allow
false
```

Evaluate the policy with optimization enabled, with the same input:

```shell
$ opa eval -O 2 -e policy/allow -d policy.rego -i input.json -f raw data.policy.allow
true
```

The result is wrong: the check that the `role` is defined is gone. The optimized policy can be inspected by building a bundle with the same optimization level:

```shell
opa build -t rego -O 2 -e policy/allow -o bundle.tar.gz policy.rego
mkdir out && tar -xzf bundle.tar.gz -C out
cat out/optimized/policy.rego
```

gives:

```rego
package policy

default allow := false

allow if not input.user.role = "banned"
```

With a fixed release, the optimized rule keeps the check:

```rego
allow if {
	not input.user.role = "banned"
	_ = input.user.role
}
```

### Impact

Incorrect policy decision (fail-open) caused by an unsound optimization. Applications that rely on OPA decisions from optimized bundles (`opa build -O 2`) or from partial evaluation (the Compile API and data filters, `rego.WithPartialEval`) are affected if a policy binds a possibly missing value and only uses it under `not`. A request that omits the value can be allowed where the policy denies it, or a data filter can return more data than intended. This requires the policy to have the shape above and the attacker to control, or be able to omit, the value (for example a field of `input`, or data that is loaded outside the bundle roots). OPA itself is not compromised: the impact falls on the application relying on the decision.

## Affected products

| Ecosystem | Package name                     | Affected versions | Patched versions |
|-----------|----------------------------------|-------------------|------------------|
| N/A       | OPA                              | <= 1.23.2         | 1.23.3           |
| Go        | github.com/open-policy-agent/opa | <= 1.23.2         | 1.23.3           |

## Severity

CVSS:4.0/AV:N/AC:L/AT:P/PR:N/UI:N/VC:N/VI:N/VA:N/SC:H/SI:H/SA:N (7.0 High)

## Weaknesses

## Credits

Reporter 1: https://github.com/alech
Reporter 2: https://github.com/wnoelll
Reporter 3: https://github.com/Commando-X