---
title: Policy Performance
sidebar_position: 5
---

## High Performance Policy Decisions

Some use cases require very low-latency policy decisions. For example, a microservice API authorization decision might
have a budget in the order of 1 millisecond. OPA is a general-purpose policy engine and supports some features and
techniques to address high-performance use cases.

### Linear fragment

For such high-performance use cases, there is a fragment of the Rego language which has been engineered to evaluate
in near constant time. Adding more rules to the policy will not significantly increase the evaluation time.

For example, the following rule has one local variable `user`, and that variable can only be assigned one value. Intuitively, evaluating this rule requires checking each of the conditions in the body, and if there were N of these rules, evaluation would only require walking over each of them as well.

```rego
package linear

allow if {
    some user
    input.method == "GET"
    input.path = ["accounts", user]
    input.user == user
}
```

### Use objects over arrays

<SideBySideContainer>
<SideBySideColumn>

```rego title="Bad"
# Array of objects where each object has a unique identifier
d := [{"id": "a123", "first": "alice", "last": "smith"},
      {"id": "a456", "first": "bob", "last": "jones"},
      {"id": "a789", "first": "clarice", "last": "johnson"}
      ]
# search through all elements of the array to find the ID
d[i].id == "a789"
d[i].first ...
```

One common mistake people make is using arrays when they could use objects. For
example, below is an array of ID/first-name/last-names where ID is unique, and
you're looking up the first-name/last-name given the ID.

</SideBySideColumn>
<SideBySideColumn>

```rego title="Good"
# Use object whose keys are the IDs for the objects.
#   Looking up an object given its ID requires NO search
d := {"a123": {"first": "alice", "last": "smith"},
      "a456": {"first": "bob", "last": "jones"},
      "a789": {"first": "clarice", "last": "johnson"}
     }
# no search required
d["a789"].first ...
```

Instead, use a dictionary where the key is the ID and the value is the
first-name/last-name. Given the ID, you can look up the name information
directly.

</SideBySideColumn>
</SideBySideContainer>

### Use indexed statements

The linear-time fragment ensures that the cost of evaluation is no larger than the size of the policy. OPA lets you write non-linear policies, because sometimes you need to, and because sometimes it's convenient. The blog on [partial evaluation](/blog/partial-evaluation-162750eaf422) describes one mechanism for converting non-linear policies into linear policies.

But as the size of the policy grows, the cost of evaluation grows with it. Sometimes the policy can grow large enough that even the linear-fragment fails to meet the performance budget.

In the linear fragment, OPA includes special algorithms that **index rules efficiently**, sometimes making evaluation constant-time, even as the policy grows. The more effective the indexing is the fewer rules need to be evaluated.

Here is an example policy from the [rule-indexing blog](/blog/optimizing-opa-rule-indexing-59f03f17caf3) giving the details for these algorithms. See the rest of this section for details on indexed statements.

```rego
package indexed

default allow := false

allow if {
    some user
    input.method == "GET"
    input.path = ["accounts", user]
    input.user == user
}

allow if {
    input.method == "GET"
    input.path == ["accounts", "report"]
    "admin" in roles[input.user]
}

allow if {
    input.method == "POST"
    input.path == ["accounts"]
    "admin" in roles[input.user]
}

roles := {
    "bob": ["admin", "hr"],
    "alice": ["procurement"],
}
```

<RunSnippet files="#input.json" command="data.indexed.allow"/>

```json
{
  "user": "bob",
  "path": ["accounts", "bob"],
  "method": "GET"
}
```

<RunSnippet id="input.json"/>

#### How a lookup works

The index records, for each rule, the conditions its body puts on references like `input.method`: equal to a value, holding a value, starting with a string, and the others described below. One condition per reference: several values for one reference, like `input.x in {1, 2}`, make one condition that holds if any of them matches. A rule whose body has an `or`, or iterates over a literal, has one set of conditions for each way it can hold, each of which is enough for the rule.

A lookup goes through the indexed references, the most selective first: those whose conditions an input is expected to satisfy for the fewest rules. It asks the input for each value once, finds the conditions that value satisfies, and drops every set with a condition on that reference that the value does not satisfy. A rule is handed to evaluation when one of its sets is left once every reference it tests has been asked for. A reference is only asked for while some set with a condition on it can still hold, so the references only a few rules test are not looked at once those rules are out.

```mermaid
flowchart TD
    next["next indexed reference, most selective first"] --> skip{"can a set with a condition<br/>on it still hold?"}
    skip -- no --> more
    skip -- yes --> ask["ask the input for its value"]
    ask --> match["find the conditions the value satisfies"]
    match --> drop["drop the sets whose condition on it<br/>the value does not satisfy"]
    drop --> more{"more references?"}
    more -- yes --> next
    more -- no --> left["rules with a set left, and rules without conditions"]
    left --> check["check, per rule: references it needs defined,<br/>lookups into collections"]
    check --> eval["evaluate those rules"]
```

For the policy above, the index records these conditions. Both references are tested by every rule, and `input.path` tells them apart better, so it comes first. `input.user` is only required to be defined, which is checked on each rule left; `roles[input.user]` is not indexed, as `roles` is a rule.

| rule | `input.path`             | `input.method` | checked on the rule  |
| ---- | ------------------------ | -------------- | -------------------- |
| 1    | `["accounts", _]`        | `"GET"`        | `input.user` defined |
| 2    | `["accounts", "report"]` | `"GET"`        | `input.user` defined |
| 3    | `["accounts"]`           | `"POST"`       | `input.user` defined |

With the input above, the lookup goes:

| step | asks for       | value                 | rules left |
| ---- | -------------- | --------------------- | ---------- |
| 1    | `input.path`   | `["accounts", "bob"]` | 1          |
| 2    | `input.method` | `"GET"`               | 1          |
| 3    | `input.user`   | `"bob"`, defined      | 1          |

So the first rule is evaluated, and the second and third are not.

A value the index cannot know, as in partial evaluation, satisfies every condition on its reference. References a rule only needs to be defined, and lookups into a collection such as `data.groups[g].members[input.user]`, are checked for each rule the count leaves.

#### Equality statements

For simple equality statements (`=` and `==`) to be indexed one side must be a non-nested reference that does not contain any variables and the other side must be a variable, scalar, or array (which may contain scalars and variables).

A reference whose **last** element is a variable is indexed as well, as long as the other side is a scalar. The indexer then indexes the ground prefix of the reference, selecting the rules whose scalar occurs among the values found there — the exact match is still established when the rule body is evaluated. For example:

| Expression                  | Indexed | Notes                                                 |
| --------------------------- | ------- | ----------------------------------------------------- |
| `input.x`                   | yes     |                                                       |
| `input.x == "foo"`          | yes     |                                                       |
| `input.x.y == "bar"`        | yes     |                                                       |
| `input.x == ["foo", i]`     | yes     |                                                       |
| `input.x[i] == "foo"`       | yes     | ground prefix `input.x` is indexed                    |
| `input.x[_] == "foo"`       | yes     | ground prefix `input.x` is indexed                    |
| `input.x[input.y] == "foo"` | yes     | ground prefix `input.x` is indexed                    |
| `input.x[i].y == "foo"`     | no      | variable is not the reference's last element          |
| `input.x[i] == ["foo"]`     | no      | non-scalar value on a reference containing a variable |

#### Glob statements

For `glob.match(pattern, delimiter, match)` statements to be indexed the pattern must be recognized by the indexer and the match be a non-nested reference that does not contain any variables. The indexer recognizes patterns containing the normal glob (`*`) operator but not the super glob (`**`) or character pattern matching operators. The `*` operator is only recognized when it forms a complete delimiter-separated segment of the pattern; for example, `"a*"` with delimiter `[":"]` is not indexed because the `*` is embedded in a larger segment. When several delimiters are given, any of them separates a segment. Statements that pass `null` as the delimiter are never indexed.

| Expression                                     | Indexed | Notes                      |
| ---------------------------------------------- | ------- | -------------------------- |
| `glob.match("foo:*:bar", [":"], input.x)`      | yes     |                            |
| `glob.match("foo:**:bar", [":"], input.x)`     | no      | pattern contains `**`      |
| `glob.match("foo:*:bar", [":"], input.x[i])`   | no      | match contains variable(s) |
| `glob.match("a*", [":"], input.x)`             | no      | `*` embedded in a segment  |
| `glob.match("foo:*/bar", [":", "/"], input.x)` | yes     | any delimiter separates    |
| `glob.match("foo:*:bar", null, input.x)`       | no      | delimiter is `null`        |

#### Prefix and suffix statements

For `startswith(search, base)` and `strings.any_prefix_match(search, base)` statements to be indexed the search operand must be a non-nested reference that does not contain any variables, and every base string must be known at compile time — a literal, or a variable previously assigned one. `strings.any_prefix_match` holds if any base string matches, so each of its base strings is indexed as an alternative; a base collection holding anything other than strings is not indexed at all, since indexing only part of it would exclude rules the rest would have matched. `endswith` and `strings.any_suffix_match` are indexed under the same conditions.

The prefixes recorded for one reference are held in a radix trie, so a lookup walks the input value once no matter how many prefixes are indexed. A rule set with ten prefixes and one with ten thousand cost the same to look up.

Capturing the result (`allowed := startswith(input.path, "/api")`) is not indexed: a rule producing `false` still has to be evaluated.

| Expression                                               | Indexed | Notes                                     |
| -------------------------------------------------------- | ------- | ----------------------------------------- |
| `startswith(input.path, "/api")`                         | yes     |                                           |
| `x := input.path; startswith(x, "/api")`                 | yes     | variable resolved to ref via assignment   |
| `strings.any_prefix_match(input.path, ["/a", "/b"])`     | yes     | each base string is an alternative        |
| `strings.any_prefix_match(input.path, {"/a", "/b"})`     | yes     | set literals work the same as arrays      |
| `strings.any_prefix_match(input.path, "/api")`           | yes     | a single base string is like `startswith` |
| `endswith(input.path, ".gz")`                            | yes     | anchored to the end instead               |
| `strings.any_suffix_match(input.path, [".go", ".rego"])` | yes     | each base string is an alternative        |
| `startswith(input.path, input.prefix)`                   | no      | base is not known until evaluation        |
| `strings.any_prefix_match(input.path, input.bases)`      | no      | base is not known until evaluation        |
| `strings.any_prefix_match(input.path, ["/a", input.b])`  | no      | base collection is not all literals       |
| `startswith(input.path[i], "/api")`                      | no      | search contains variable(s)               |
| `x := startswith(input.path, "/api"); x == true`         | no      | result is captured                        |

:::info
A prefix or suffix statement is indexed the way `glob.match` is, and shares its one rough edge: a rule whose search operand turns out not to be a string is excluded by the index, so the type error the call would have raised is not raised. This only shows with [strict built-in errors](./policy-language#errors) enabled, where the query would otherwise have failed rather than been undefined.
:::

#### Membership (`in`) statements

For `value in collection` statements to be indexed, the value must be a scalar (or a variable previously assigned a scalar), and the collection must be either a non-nested reference without variables, or a literal set, array, or object.

The value can also be an element of a collection, as in `input.roles[_] in {"admin", "user"}`. The index then selects the rules where `input.roles` holds one of the literal's members, which must all be scalars.

Both directions of membership are supported:

| Expression                                      | Indexed | Notes                                   |
| ----------------------------------------------- | ------- | --------------------------------------- |
| `input.role in {"admin", "user"}`               | yes     |                                         |
| `"admin" in input.roles`                        | yes     |                                         |
| `input.roles[_] == "admin"`                     | yes     | treated as `"admin" in input.roles`     |
| `some r in input.roles; r == "admin"`           | yes     | treated as `"admin" in input.roles`     |
| `input.roles[_] in {"admin", "user"}`           | yes     | `input.roles` holds one of them         |
| `some r in input.roles; r in {"admin", "user"}` | yes     | `input.roles` holds one of them         |
| `x := input.role; x in {"admin", "user"}`       | yes     | variable resolved to ref via assignment |
| `some k, v in input.obj; v == "admin"`          | yes     | the values, as `"admin" in input.obj`   |
| `{"nested": "obj"} in input.items`              | no      | non-scalar membership value             |
| `input.roles[_] in {"admin", ["user"]}`         | no      | non-scalar member in the literal        |

A lookup for `"admin" in input.roles` walks `input.roles`, so its cost grows with the collection. For large collections, prefer an object and `input.roles["admin"]`; see [Use objects over arrays](#use-objects-over-arrays).

#### Bare reference statements

A bare reference used as a boolean check (without an explicit comparison) is also indexed. The indexer selects rules that reference the ref and skips rules that don't — the actual truthiness check still happens during evaluation.

| Expression   | Indexed | Notes                         |
| ------------ | ------- | ----------------------------- |
| `input.x`    | yes     |                               |
| `input.x.y`  | yes     |                               |
| `input.x[i]` | no      | reference contains a variable |

A reference into base data whose last element is the only variable in it is a lookup in the collection at the ground prefix, and is indexed on that last element:

```rego
allow if data.groups.admins.members[input.subject]
```

The collection's keys are not known when the index is built, so the index asks the collection as the lookup runs — one hash lookup, whatever the collection holds, and nothing stored per member. Reading it then, rather than at build time, also means a collection whose data has since changed, or that a `with` statement has replaced, is seen as it is now.

Only an object is indexed this way. A set would answer the same question, but base data comes from JSON and holds none; the only thing an array can be asked for is a position, which tells a ruleset's rules apart only where their lengths differ. Nor is `input.subject in data.groups.admins.members` indexed — `in` asks after the collection's _values_, which is a walk for either.

The key can also come from an element of a collection in the input or base data, as in `data.groups.admins.members[input.subjects[_]]`. Here `input.subjects` is a list of names, and `members` is an object whose keys are names, so the rule can match only if at least one name in `input.subjects` is a key of `members`. The index checks this before evaluating the rule, and skips the rule if no name matches.

The collection is only asked about where every candidate is going to be evaluated anyway. A ruleset whose definitions all produce the same value lets evaluation stop at the first that holds, and asking about all of them to exclude any would be the work evaluation was about to do. Partial evaluation always asks, since its residual is built from every candidate, and so does a ruleset that cannot stop early — a partial set or object, or definitions that disagree on the value.

| Expression                                    | Indexed | Notes                                 |
| --------------------------------------------- | ------- | ------------------------------------- |
| `data.groups.devs.members[input.subject]`     | yes     | asks the collection for a key         |
| `data.groups.devs.members[input.subjects[_]]` | yes     | asks the collection for each element  |
| `data.groups[input.g].members[input.subject]` | no      | prefix contains a variable            |
| `data.groups.devs.members[input.s[i].ids[j]]` | no      | key is in a collection of collections |
| `input.groups.devs.members[input.subject]`    | no      | collection is not in base data        |

#### Logical (`and`/`or`) statements

Statements joined by the [`and` and `or` keywords](./policy-reference/keywords/logical) are indexed on the indexable statements found inside their operands, following the rules above. An `and` requires both of its operands, so each is indexed on its own and an operand with nothing indexable in it still leaves the other to narrow the rule. An `or` requires only one of its operands, so it is indexed only when every operand has something indexable: an operand that doesn't could be satisfied by any input, leaving nothing the rule can be excluded on. Combining the two multiplies the ways a rule can be reached, as in `{input.a == 1 or input.a == 2} and {input.b == 1 or input.b == 2}`, which has four; past 32 for a single rule only the conditions common to every combination are indexed.

A [collection lookup](#bare-reference-statements) works differently from the other statements. An indexed statement, such as `input.x == 1`, is a way to reach a rule, because its value is known when the index is built. A lookup, such as `data.g.a[input.u]`, is not, because the keys of the collection are not known then. The index checks a lookup at query time, on each rule that it has already reached.

Inside an `and`, the index checks the lookups of both operands. In `{input.x == 1} and {data.g.a[input.u]}`, the index finds the rule when `input.x` is 1. It then checks that `input.u` is a key of `data.g.a`. If it is not, the index skips the rule. Inside an `or`, the index checks a lookup only if every operand looks up the same key. It then makes one lookup that holds if the key is in the collection of any operand. Lookups do not count towards the limit of 32.

An `or` that mixes a lookup with an indexed statement gets neither, because the lookup gives no way to reach the rule and the indexed statement gives no lookup to check. So the index does not use `{data.g.a[input.u]} or {input.u == "a"}`, even though both operands use `input.u`.

| Expression                                   | Indexed | Notes                                   |
| -------------------------------------------- | ------- | --------------------------------------- |
| `input.x == 1 and input.y == 2`              | yes     | both operands narrow the rule           |
| `input.x == 1 and count(input.y) == 3`       | yes     | indexed on `input.x` only               |
| `input.x == 1 or input.x == 2`               | yes     | either value of `input.x` matches       |
| `input.x == 1 or input.y == 2`               | yes     | both operands are indexed               |
| `{data.g.a[input.u]} or {data.g.b[input.u]}` | yes     | `input.u` is a key of either collection |
| `input.x == 1 or count(input.y) == 3`        | no      | `count(...)` is not indexable           |
| `not (input.x == 1 and input.y == 2)`        | no      | negated expressions are never indexed   |
| `{data.g.a[input.u]} or {data.g.b[input.v]}` | no      | the operands look up different keys     |
| `{data.g.a[input.u]} or {input.u == "a"}`    | no      | mixes a lookup with a value check       |

#### Statements over a local iterating a literal

A statement that uses a local iterating a literal set, array or object of scalars is indexed as the `or` of the statement with each element in place of the local, following the rules above:

```rego
allow if {
    some r in {"viewer", "editor"}
    input.role == r
    # indexed as: {input.role == "viewer"} or {input.role == "editor"}
}
```

A local assigned such a local, as in `y := x`, ranges over the same literal. A key and a value iterated together, as in `some k, v in {"a": 1, "b": 2}` or `some i, x in ["a", "b"]`, are substituted in pairs. A statement using several such locals is indexed over every combination of their elements, up to 4096 of them.

As with `or`, each element of a value or reference is a way to reach the rule, so past 32 the rule is not indexed on the statement. Collection lookups are not ways to reach the rule, so there is no such limit on them. Where only a value varies, `input.role in {"viewer", "editor"}` says the same and has no such limit either: its values share one level of the index.

Each statement is indexed on its own: in `some k in {"a", "b"}; input.k == k; data.p[k].on`, the index requires `input.k` to be one of the elements and `data.p[e].on` to hold for one of them, not necessarily the same one; evaluation checks that they agree.

| Expression                                                                             | Indexed | Notes                                                                                          |
| -------------------------------------------------------------------------------------- | ------- | ---------------------------------------------------------------------------------------------- |
| `some r in {"viewer", "editor"}`<br/>`input.role == r`                                 | yes     | either value of `input.role` matches                                                           |
| `some k in ["a", "b"]`<br/>`input.x[k] == 1`                                           | yes     | arrays work the same as sets                                                                   |
| `some g in {"devs", "ops"}`<br/>`data.groups[g].members[input.subject]`                | yes     | `input.subject` is a key of either                                                             |
| `some g in {"devs", "ops"}`<br/>`h := g`<br/>`data.groups[h].members[input.subject]`   | yes     | `h` ranges over the literal too                                                                |
| `gs := {"devs", "ops"}`<br/>`some g in gs`<br/>`data.groups[g].members[input.subject]` | yes     | the literal can be assigned to a local first                                                   |
| `some g, p in {"users": "read"}`<br/>`data.groups[g].perms[p][input.subject]`          | yes     | `g` and `p` are substituted in pairs                                                           |
| `some r in input.roles`<br/>`input.role == r`                                          | no      | not a literal                                                                                  |
| `some r in data.policy.roles`<br/>`input.role == r`                                    | no      | not a literal, even if a rule produces one                                                     |
| `some r in {"a", ["b"]}`<br/>`input.role == r`                                         | no      | the literal holds a <GlossaryTooltip term="composite-values">composite value</GlossaryTooltip> |

#### Several values for one reference

Some statements leave a rule with more than one value for a single reference: `strings.any_prefix_match` with several base strings, or `in` over a collection. The rule is indexed under each of those values.

Every reference a rule constrains is indexed, whichever statements its values come from: a rule is a candidate for an input when, for each reference, one of its values matches.

| Rule body                                                                                              | Indexed on           |
| ------------------------------------------------------------------------------------------------------ | -------------------- |
| `strings.any_prefix_match(input.path, ["/a", "/b"]); input.method == "GET"`                            | both references      |
| `input.x in {1, 2}; input.y == 3`                                                                      | both references      |
| `input.x in {1, 2}; input.y in {3, 4}`                                                                 | both references      |
| `strings.any_prefix_match(input.path, ["/a", "/b"]); input.x in {1, 2}`                                | both references      |
| `input.x in [[1], [2]]; input.y == 3`                                                                  | both references      |
| `strings.any_prefix_match(input.p, ["/a", "/b"]); strings.any_suffix_match(input.n, [".go", ".rego"])` | both references      |
| `strings.any_prefix_match(input.p, ["/a", "/b"]); strings.any_suffix_match(input.p, [".go", ".rego"])` | one end of `input.p` |

Requiring base strings at both ends of the _same_ reference is the one case indexed only in part. The two sets are leaves of two tries, and a leaf cannot be made to depend on the other trie's answer, so the index tests one end and leaves the other to evaluation. Indexing both would admit a value matching either one, where the rule requires both, so it would hand more rules to evaluation than testing one end does. The end kept is the one whose shortest base string is longest: a set admits a value matching any one of its bases, so its shortest base is what decides how much it admits — `["/"]` admits every absolute path however many longer prefixes sit beside it.

#### References rooted at a local variable

Building a reference on top of a local variable does not defeat the indexer. When the head of a reference is a variable that was assigned a reference earlier in the rule body, the indexer resolves that head and indexes the statement as if the whole reference had been spelled out: `x := input; x.foo == "a"` is indexed just like `input.foo == "a"`.

The head must resolve to a reference rooted at `input` or `data`, and the resolved reference is then subject to exactly the same conditions as one written out by hand. A head that resolves to a document produced by another rule is not indexed, since the indexer only looks up base documents. `in`, `glob.match` and the prefix and suffix statements benefit from the same resolution: the compiler hoists their reference operand into a local variable of its own, which the indexer then resolves.

The resolution also applies where a local stands in for a whole value rather than the head of a reference, chained assignments included, and inside the operands of an `and` or `or`, where a local assigned in the enclosing rule body still resolves.

A local assigned a scalar can also stand anywhere inside a reference: `x := "foo"; data.policy[x].yz == "v"` is indexed as `data.policy.foo.yz == "v"` is, and so is a reference holding a local assigned such a local.

| Expression                                           | Indexed | Notes                                             |
| ---------------------------------------------------- | ------- | ------------------------------------------------- |
| `x := input; x.foo == "a"`                           | yes     | indexed as `input.foo == "a"`                     |
| `x := input.a.b; x.c == "a"`                         | yes     | indexed as `input.a.b.c == "a"`                   |
| `x := input.a; y := x; y.b == "a"`                   | yes     | chains of assignments resolve                     |
| `x := input.role; y := x; y == "a"`                  | yes     | indexed as `input.role == "a"`                    |
| `x := input; "a" in x.foo`                           | yes     |                                                   |
| `x := input; glob.match("a/*", ["/"], x.foo)`        | yes     |                                                   |
| `x := input; startswith(x.foo, "a/")`                | yes     |                                                   |
| `x := input; endswith(x.foo, ".gz")`                 | yes     |                                                   |
| `x := input; x.foo`                                  | yes     | bare reference                                    |
| `x := input; x.foo[i] == "a"`                        | yes     | ground prefix `input.foo` is indexed              |
| `x := "foo"; data.policy[x].yz == "v"`               | yes     | indexed as `data.policy.foo.yz == "v"`            |
| `x := "foo"; y := x; input.a[y] == 1`                | yes     | chains of assignments resolve                     |
| `x := "devs"; data.groups[x].members[input.subject]` | yes     | a [collection lookup](#bare-reference-statements) |
| `x := input; x.foo[i].bar == "a"`                    | no      | variable is not the last element                  |
| `x := {"a": 1}; x.a == 1`                            | no      | head does not resolve to a reference              |
| `x := some_rule; x.foo == "a"`                       | no      | resolved reference is a virtual document          |
| `f(x) if x.foo == "a"`                               | no      | head is a function argument                       |

### Early Exit in Rule Evaluation

In general, OPA has to iterate all potential variable bindings to determine the outcome
of a query. However, there are conditions under which additional iterations cannot change
the result:

1. A set of complete document rules that only have one, ground value.
2. A set of function rules that only have one, ground value.

The most common case for this are a set of `allow` rules:

```rego
package earlyexit

allow if {
    input.user == "alice"
}

allow if {
    input.user == "bob"
}

allow if {
    input.group == "admins"
}
```

since `allow if { ... }` is a shorthand for `allow := true if { ... }`.

Intuitively, the value can be anything that does not contain a variable:

```rego
package earlyexit.examples

# p, q, r and s could be evaluated with early-exit semantics:

p if {
    # ...
}

q := 123 if {
    # ...
}

r := {"hello": "world"} if {
    # ...
}

s(x) := 12 if {
    # ...
}

# u, v, w, and y could _not_

u contains x if { # not a complete document rule, but a partial set
    x := 911
}

v := x if { # x is a variable, not ground
    x := true
}

w := {"foo": x} if { # a compound term containing a variable
    x := "bar"
}

y(z) := r if { # variable value, not ground
    r := z + 1
}
```

When "early exit" is possible for a (set of) rules, iterations inside that rule will be
**cancelled** as soon as one binding matches the rule body:

```rego
package earlyexit.iteration

p if {
    some p
    data.projects[p] == "project-a"
}
```

Since there's no possibility that could change the outcome of `data.earlyexit.iteration.p`
once a variable binding is found that satisfies the conditions, no further iteration will
occur.

The check if "early exit" is applicable for a query happens _after_ the indexing lookup,
so in this contrived example, an evaluation with input `{"user": "alice"}` _would_ exit
early; an evaluation with `{"user": "bob", "group": "admins"}` _would not_:

```rego
package earlyexit

allow if {
    input.user == "alice"
}

allow := false if {
    input.user == "bob"
}

allow if {
    input.group == "admins"
}
```

This is because the index lookup for `{"user": "bob", "group": "admins"}` returns two complete
document rules with _different values_, `true` and `false`, whereas the indexer query for
`{"user": "alice"}` only returns rules with value `true`.

### Comprehension Indexing

Rego does not support mutation. As a result, certain operations like "group by" require
use of comprehensions to aggregate values. To avoid O(n^2) runtime complexity in
queries/rules that perform group-by, OPA may compute and memoize the entire collection
produced by comprehensions at once. This ensures that runtime complexity is O(n) where
n is the size of the collection that group-by/aggregation is being performed on.

For example, suppose the policy must check if the number of ports exposed on an interface
exceeds some threshold (e.g., any interface may expose up to 100 ports.) The policy is given
the port->interface mapping as a JSON array under `input`:

```json
{
  "exposed": [
    {
      "interface": "eth0",
      "port": 8080
    },
    {
      "interface": "eth0",
      "port": 8081
    },
    {
      "interface": "eth1",
      "port": 443
    },
    {
      "interface": "lo1",
      "port": 5000
    }
  ]
}
```

In this case, the policy must count the number of ports exposed on each interface. To do this,
the policy must first aggregate/group the ports by the interface name. Conceptually,
the policy should generate a document like this:

```json
{
  "exposed_ports_by_interface": {
    "eth0": [8080, 8081],
    "eth1": [443],
    "lo1": [5000]
  }
}
```

Since multiple ports could be exposed on a single interface, the policy must use a <GlossaryTooltip term="comprehensions">comprehension</GlossaryTooltip> to
aggregate the port values by the interface names. To implement this logic in Rego:

```rego
some i
intf := input.exposed[i].interface
ports := [port | some j; input.exposed[j].interface == intf; port := input.exposed[j].port]
```

Without comprehension indexing, this query would be O(n^2) where n is the size of `input.exposed`.
However, with comprehension indexing, the query remains O(n) because OPA only computes the comprehension
_once_. In this case, the comprehension is evaluated and all possible values of `ports` are computed
at once. These values are indexed by the assignments of `intf`.

To implement the policy above:

```rego
package example

deny contains msg if {
    some i
    count(exposed_ports_by_interface[i]) > 100
    msg := sprintf("interface '%v' exposes too many ports", [i])
}

exposed_ports_by_interface := {intf: ports |
    some i
    intf := input.exposed[i].interface
    ports := [port |
        some j
        input.exposed[j].interface == intf
        port := input.exposed[j].port
    ]
}
```

Indices can be built for comprehensions (nested or not) that generate collections (i.e., arrays, sets, or objects)
based on variables in an outer query. In the example above:

- `intf` is the variable in the outer query.
- `[port | some j; input.exposed[j].interface == intf; port := input.exposed[j].port]` is the comprehension.
- `ports` is the variable the collection is assigned to.

In order to be indexed, comprehensions must meet the following conditions:

1. The comprehension appears in an assignment or unification statement.
1. The expression containing the comprehension does not include a `with` statement.
1. The expression containing the comprehension is not negated.
1. The comprehension body is safe when considered independent of the outer query.
1. The comprehension body closes over at least one variable in the outer query and none of these variables appear as outputs in references or `walk()` calls or inside nested comprehensions.

The following examples shows rules that are **not** indexed:

```rego
package example

not_indexed_because_missing_assignment if {
    x := input[_]
    [y | some y; x == input[y]]
}

not_indexed_because_includes_with if {
    x := input[_]
    ys := [y | some y; x := input[y]] with input as {}
}

not_indexed_because_negated if {
    x := input[_]
    not data.arr = [y | some y; x := input[y]]
}

not_indexed_because_safety if {
    obj := input.foo.bar
    x := obj[_]
    ys := [y | some y; x == obj[y]]
}

not_indexed_because_no_closure if {
    ys := [y | x := input[y]]
}

not_indexed_because_reference_operand_closure if {
    x := input[y].x
    ys := [y | x == input[y].z[_]]
}

not_indexed_because_nested_closure if {
    x := 1
    y := 2
    _ = [i |
        x == input.foo[i]
        _ = [j | y == input.bar[j]]
    ]
}
```

> The 4th and 5th restrictions may be relaxed in the future.

### Profiling

You can also profile your policies using `opa eval`. The profiler is useful if you need to understand
why policy evaluation is slow.

The `opa eval` command provides the following profiler options:

| Option            | Detail                                                                                                                                                                                                                                   | Default                                                                           |
| ----------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| `--profile`       | Enables expression profiling and outputs profiler results.                                                                                                                                                                               | off                                                                               |
| `--profile-sort`  | Criteria to sort the expression profiling results. This options implies `--profile`.                                                                                                                                                     | `total_time_ns` => `num_eval` => `num_redo` => `num_gen_expr` => `file` => `line` |
| `--profile-limit` | Desired number of profiling results sorted on the given criteria. This options implies `--profile`.                                                                                                                                      | 10                                                                                |
| `--count`         | Desired number of evaluations that profiling metrics are to be captured for. With `--format=pretty`, the output will contain min, max, mean and the 90th and 99th percentile. All collected percentiles can be found in the JSON output. | 1                                                                                 |

#### Sort criteria for the profile results

- `total_time_ns` - Results are displayed is decreasing order of _expression evaluation time_
- `num_eval` - Results are displayed is decreasing order of _number of times an expression is evaluated_
- `num_redo` - Results are displayed is decreasing order of _number of times an expression is re-evaluated(redo)_
- `num_gen_expr` - Results are displayed is decreasing order of _number of generated expressions_
- `file` - Results are sorted in reverse alphabetical order based on the _rego source filename_
- `line` - Results are displayed is decreasing order of _expression line number_ in the source file

When the sort criteria is not provided `total_time_ns` has the highest sort priority
while `line` has the lowest.

The `num_gen_expr` represents the number of expressions generated for a given statement on a particular line. For example,
take the following policy:

```rego
package test

p if {
    a := 1
    b := 2
    c := 3
    x = a + (b * c)
}
```

Profiling the above policy produces something like the following output:

```
+----------+----------+----------+--------------+-------------+
|   TIME   | NUM EVAL | NUM REDO | NUM GEN EXPR |  LOCATION   |
+----------+----------+----------+--------------+-------------+
| 20.291µs | 3        | 3        | 3            | test.rego:8 |
| 1µs      | 1        | 1        | 1            | test.rego:7 |
| 2.333µs  | 1        | 1        | 1            | test.rego:6 |
| 6.333µs  | 1        | 1        | 1            | test.rego:5 |
| 84.75µs  | 1        | 1        | 1            | data        |
+----------+----------+----------+--------------+-------------+
```

The first entry indicates that line `test.rego:8` has a `EVAL/REDO` count of `3`. Looking at the expression on line `test.rego:8`, i.e. `x = a + b * c`, it is not immediately clear why this line has a `EVAL/REDO` count of `3`. Note also that there
are `3` generated expressions (i.e. `NUM GEN EXPR`) at line `test.rego:8`. This is because the compiler rewrites the above policy to
something like below:

`p = true if { __local0__ = 1; __local1__ = 2; __local2__ = 3; mul(__local1__, __local2__, __local3__); plus(__local0__, __local3__, __local4__); x = __local4__  }`

And that line `test.rego:8` is rewritten to `mul(__local1__, __local2__, __local3__); plus(__local0__, __local3__, __local4__); x = __local4__` which
results in a `NUM GEN EXPR` count of `3`. Hence, the `NUM GEN EXPR` count can help to better understand the `EVAL/REDO` counts
for a given expression and also provide more clarity into the profile results and how policy evaluation works.

#### Example Policy

The different profiling examples shown later on this page use the below
sample policy.

```rego
package rbac

# Example input request

inp := {
    "subject": "bob",
    "resource": "foo123",
    "action": "write",
}

# Example RBAC configuration.
bindings := [
    {
        "user": "alice",
        "roles": ["dev", "test"],
    },
    {
        "user": "bob",
        "roles": ["test"],
    },
]

roles := [
    {
        "name": "dev",
        "permissions": [
            {"resource": "foo123", "action": "write"},
            {"resource": "foo123", "action": "read"},
        ],
    },
    {
        "name": "test",
        "permissions": [{"resource": "foo123", "action": "read"}],
    },
]

# Example RBAC policy implementation.

default allow := false

allow if {
    some role_name
    user_has_role[role_name]
    role_has_permission[role_name]
}

user_has_role contains role_name if {
    binding := bindings[_]
    binding.user == inp.subject
    role_name := binding.roles[_]
}

role_has_permission contains role_name if {
    role := roles[_]
    role_name := role.name
    perm := role.permissions[_]
    perm.resource == inp.resource
    perm.action == inp.action
}
```

#### Example: Display all profile results with default ordering criteria

```bash
opa eval --data rbac.rego --profile --format=pretty 'data.rbac.allow'
```

**Sample Output**

```ruby
false
+------------------------------+---------+
|            METRIC            |  VALUE  |
+------------------------------+---------+
| timer_rego_load_files_ns     | 769583  |
| timer_rego_module_compile_ns | 1652125 |
| timer_rego_module_parse_ns   | 482417  |
| timer_rego_query_compile_ns  | 23042   |
| timer_rego_query_eval_ns     | 440542  |
| timer_rego_query_parse_ns    | 36250   |
+------------------------------+---------+
+-----------+----------+----------+--------------+-----------------+
|   TIME    | NUM EVAL | NUM REDO | NUM GEN EXPR |    LOCATION     |
+-----------+----------+----------+--------------+-----------------+
| 237.126µs | 1        | 1        | 1            | data.rbac.allow |
| 25.75µs   | 1        | 1        | 1            | docs.rego:13    |
| 17.5µs    | 1        | 1        | 1            | docs.rego:40    |
| 6.832µs   | 2        | 1        | 1            | docs.rego:50    |
| 5.042µs   | 1        | 1        | 1            | docs.rego:44    |
| 4.666µs   | 1        | 0        | 1            | docs.rego:45    |
| 4.209µs   | 1        | 1        | 1            | docs.rego:58    |
| 3.792µs   | 1        | 2        | 1            | docs.rego:49    |
| 3.666µs   | 1        | 2        | 1            | docs.rego:55    |
| 3.167µs   | 1        | 1        | 1            | docs.rego:24    |
+-----------+----------+----------+--------------+-----------------+
```

As seen from the above table, all results are displayed. The profile results are
sorted on the default sort criteria.

To evaluate the policy multiple times, and aggregate the profiling data over those
runs, pass `--count=NUMBER`:

```bash
opa eval --data rbac.rego --profile --format=pretty --count=10 'data.rbac.allow'
```

**Sample Output**

```ruby
false
+------------------------------+--------+---------+----------+------------------------+--------------+
|            METRIC            |  MIN   |   MAX   |   MEAN   |          90%           |     99%      |
+------------------------------+--------+---------+----------+------------------------+--------------+
| timer_rego_load_files_ns     | 140167 | 1092875 | 387233.3 | 1.0803291e+06          | 1.092875e+06 |
| timer_rego_module_compile_ns | 447208 | 1178542 | 646295.9 | 1.1565419000000001e+06 | 1.178542e+06 |
| timer_rego_module_parse_ns   | 121458 | 1041333 | 349183.2 | 1.022583e+06           | 1.041333e+06 |
| timer_rego_query_compile_ns  | 17542  | 47875   | 25758.4  | 47450                  | 47875        |
| timer_rego_query_eval_ns     | 47666  | 136625  | 68200    | 132762.5               | 136625       |
| timer_rego_query_parse_ns    | 14334  | 46917   | 26270.9  | 46842                  | 46917        |
+------------------------------+--------+---------+----------+------------------------+--------------+
+---------+----------+---------+----------+----------+----------+----------+--------------+-----------------+
|   MIN   |   MAX    |  MEAN   |   90%    |   99%    | NUM EVAL | NUM REDO | NUM GEN EXPR |    LOCATION     |
+---------+----------+---------+----------+----------+----------+----------+--------------+-----------------+
| 5.208µs | 27µs     | 9.008µs | 25.525µs | 27µs     | 1        | 1        | 1            | data.rbac.allow |
| 4.126µs | 17µs     | 7.196µs | 16.479µs | 17µs     | 1        | 1        | 1            | docs.rego:13    |
| 3.958µs | 12.833µs | 6.116µs | 12.583µs | 12.833µs | 1        | 1        | 1            | docs.rego:40    |
| 3.459µs | 10.708µs | 5.354µs | 10.499µs | 10.708µs | 2        | 1        | 1            | docs.rego:50    |
| 3.291µs | 9.209µs  | 4.912µs | 9.096µs  | 9.209µs  | 1        | 1        | 1            | docs.rego:44    |
| 3.209µs | 8.75µs   | 4.637µs | 8.62µs   | 8.75µs   | 1        | 0        | 1            | docs.rego:45    |
| 3.042µs | 8.333µs  | 4.491µs | 8.233µs  | 8.333µs  | 1        | 1        | 1            | docs.rego:51    |
| 3µs     | 7.25µs   | 4.1µs   | 7.112µs  | 7.25µs   | 1        | 1        | 1            | docs.rego:58    |
| 2.667µs | 5.75µs   | 3.783µs | 5.72µs   | 5.75µs   | 1        | 2        | 1            | docs.rego:49    |
| 2.583µs | 5.708µs  | 3.479µs | 5.595µs  | 5.708µs  | 1        | 1        | 1            | docs.rego:24    |
+---------+----------+---------+----------+----------+----------+----------+--------------+-----------------+
```

##### Example: Display top 5 profile results

```bash
opa eval --data rbac.rego --profile-limit 5 --format=pretty 'data.rbac.allow'
```

**Sample Output**

```ruby
+----------+----------+----------+--------------+-----------------+
|   TIME   | NUM EVAL | NUM REDO | NUM GEN EXPR |    LOCATION     |
+----------+----------+----------+--------------+-----------------+
| 24.624µs | 1        | 1        | 1            | data.rbac.allow |
| 15.251µs | 1        | 1        | 1            | docs.rego:13    |
| 12.167µs | 1        | 1        | 1            | docs.rego:40    |
| 9.625µs  | 2        | 1        | 1            | docs.rego:50    |
| 8.751µs  | 1        | 1        | 1            | docs.rego:44    |
+----------+----------+----------+--------------+-----------------+
```

The profile results are sorted on the default sort criteria.
Also `--profile` option is implied and does not need to be provided.

##### Example: Display top 5 profile results based on the 'number of times an expression is evaluated'

```bash
opa  eval --data rbac.rego --profile-limit 5 --profile-sort num_eval --format=pretty 'data.rbac.allow'
```

**Sample Profile Output**

```ruby
+----------+----------+----------+--------------+-----------------+
|   TIME   | NUM EVAL | NUM REDO | NUM GEN EXPR |    LOCATION     |
+----------+----------+----------+--------------+-----------------+
| 10.541µs | 2        | 1        | 1            | docs.rego:50    |
| 4.041µs  | 2        | 1        | 1            | docs.rego:56    |
| 27.876µs | 1        | 1        | 1            | data.rbac.allow |
| 19.916µs | 1        | 1        | 1            | docs.rego:40    |
| 19.416µs | 1        | 1        | 1            | docs.rego:13    |
+----------+----------+----------+--------------+-----------------+
```

As seen from the above table, the results are arranged first in decreasing
order of number of evaluations and if two expressions have been evaluated
the same number of times, the default criteria is used since no other sort criteria is provided.
In this case, `total_time_ns` => `num_redo` => `file` => `line`.
Also `--profile` option is implied and does not need to be provided.

##### Example: Display top 5 profile results based on the 'number of times an expression is evaluated' and 'number of times an expression is re-evaluated'

```bash
opa eval --data rbac.rego --profile-limit 5 --profile-sort num_eval,num_redo --format=pretty 'data.rbac.allow'
```

**Sample Profile Output**

```ruby
+---------+----------+----------+--------------+-----------------+
|  TIME   | NUM EVAL | NUM REDO | NUM GEN EXPR |    LOCATION     |
+---------+----------+----------+--------------+-----------------+
| 9.625µs | 2        | 1        | 1            | docs.rego:50    |
| 3.458µs | 2        | 1        | 1            | docs.rego:56    |
| 5.625µs | 1        | 2        | 1            | docs.rego:49    |
| 5.292µs | 1        | 2        | 1            | docs.rego:55    |
| 18.25µs | 1        | 1        | 1            | data.rbac.allow |
+---------+----------+----------+--------------+-----------------+
```

As seen from the above table, result are first arranged based on _number of evaluations_,
then _number of re-evaluations_ and finally the default criteria is used.
In this case, `total_time_ns` => `file` => `line`.
The `--profile-sort` options accepts repeated or comma-separated values for the criteria.
The order of the criteria on the command line determine their priority.

Another way to get the same output as above would be the following:

```bash
opa eval --data rbac.rego --profile-limit 5 --profile-sort num_eval --profile-sort num_redo --format=pretty 'data.rbac.allow'
```

## Benchmarking Queries

OPA provides CLI options to benchmark a single query via the `opa bench` command. This will evaluate similarly to
`opa eval` but it will repeat the evaluation (in its most efficient form) a number of times and report metrics.

### Example: Benchmark RBAC allow

Using the same [policy source as shown above](#example-policy):

```bash
opa bench --data rbac.rego 'data.rbac.allow'
```

Will result in an output similar to:

```
+-------------------------------------------+------------+
| samples                                   |      27295 |
| ns/op                                     |      45032 |
| B/op                                      |      20977 |
| allocs/op                                 |        382 |
| histogram_timer_rego_query_eval_ns_stddev |      25568 |
| histogram_timer_rego_query_eval_ns_99.9%  |     335906 |
| histogram_timer_rego_query_eval_ns_99.99% |     336493 |
| histogram_timer_rego_query_eval_ns_mean   |      40355 |
| histogram_timer_rego_query_eval_ns_median |      35846 |
| histogram_timer_rego_query_eval_ns_99%    |     133936 |
| histogram_timer_rego_query_eval_ns_90%    |      44780 |
| histogram_timer_rego_query_eval_ns_95%    |      50815 |
| histogram_timer_rego_query_eval_ns_min    |      31284 |
| histogram_timer_rego_query_eval_ns_max    |     336493 |
| histogram_timer_rego_query_eval_ns_75%    |      38254 |
| histogram_timer_rego_query_eval_ns_count  |      27295 |
+-------------------------------------------+------------+
```

These results capture metrics of `samples` runs, where only the query evaluation is measured. All time spent preparing
to evaluate (loading, parsing, compiling, etc.) is omitted.

> Note: all `*/op` results are an average over the number of `samples` (or `N` in the JSON format)

#### Options for `opa bench`

| Option       | Detail                                            | Default |
| ------------ | ------------------------------------------------- | ------- |
| `--benchmem` | Report memory allocations with benchmark results. | true    |
| `--metrics`  | Report additional query performance metrics.      | true    |
| `--count`    | Number of times to repeat the benchmark.          | 1       |

### Benchmarking OPA Tests

There is also a `--bench` option for `opa test` which will perform benchmarking on OPA unit tests. This will evaluate
any loaded tests as benchmarks. There will be additional time for any test-specific actions are included so the timing
will typically be longer than what is seen with `opa bench`. The primary use-case is not for absolute time, but to
track relative time as policies change.

Each case of a [parameterized test](./policy-testing#parameterized-tests-and-data-driven-testing) is benchmarked on
its own and reported as `<test>/<case>`, for example `data.rbac.test_roles/dev`. A case that fails is reported as
failed, and the other cases of the test are still benchmarked.

#### Options for `opa test --bench`

| Option       | Detail                                            | Default |
| ------------ | ------------------------------------------------- | ------- |
| `--benchmem` | Report memory allocations with benchmark results. | true    |
| `--count`    | Number of times to repeat the benchmark.          | 1       |

#### Example Tests

Adding a unit test file for the [policy source as shown above](#example-policy):

```rego
package rbac

test_user_has_role_dev if {
    user_has_role.dev with input as {"subject": "alice"}
}

test_user_has_role_negative if {
    not user_has_role["super-admin"] with input as {"subject": "alice"}
}
```

Which when run normally will output something like:

```
$ opa test -v ./rbac.rego ./rbac_test.rego
data.rbac.test_user_has_role_dev: PASS (605.076µs)
data.rbac.test_user_has_role_negative: PASS (318.047µs)
--------------------------------------------------------------------------------
PASS: 2/2
```

#### Example: Benchmark RBAC unit tests

```bash
opa test -v --bench ./rbac.rego ./rbac_test.rego
```

Results in output:

```
data.rbac.test_user_has_role_dev    44749      27677 ns/op      23146 timer_rego_query_eval_ns/op    12303 B/op      229 allocs/op
data.rbac.test_user_has_role_negative    44526      26348 ns/op      22033 timer_rego_query_eval_ns/op    12470 B/op      235 allocs/op
--------------------------------------------------------------------------------
PASS: 2/2
```

#### Example: Benchmark RBAC unit tests and compare with `benchstat`

The benchmark output formats default to `pretty`, but support a `gobench` format which complies with the
[Go Benchmark Data Format](https://go.googlesource.com/proposal/+/master/design/14313-benchmark-format.md).
This allows for usage of tools like [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat?utm_source=godoc) to gain additional
insight into the benchmark results and to diff between benchmark results.

Example:

```bash
opa test -v --bench --count 10 --format gobench ./rbac.rego ./rbac_test.rego | tee ./old.txt
```

Will result in an `old.txt` and output similar to:

```
BenchmarkDataRbacTestUserHasRoleDev    45152      26323 ns/op      22026 timer_rego_query_eval_ns/op    12302 B/op      229 allocs/op
BenchmarkDataRbacTestUserHasRoleNegative    45483      26253 ns/op      21986 timer_rego_query_eval_ns/op    12470 B/op      235 allocs/op
--------------------------------------------------------------------------------
PASS: 2/2
```

Repeated 10 times (as specified by the `--count` flag).

This format can then be loaded by `benchstat`:

```bash
benchstat ./old.txt
```

Output:

```
name                             time/op
DataRbacTestUserHasRoleDev                       29.8µs ±18%
DataRbacTestUserHasRoleNegative                  32.0µs ±35%

name                             timer_rego_query_eval_ns/op
DataRbacTestUserHasRoleDev                        25.0k ±18%
DataRbacTestUserHasRoleNegative                   26.7k ±35%

name                             alloc/op
DataRbacTestUserHasRoleDev                       12.3kB ± 0%
DataRbacTestUserHasRoleNegative                  12.5kB ± 0%

name                             allocs/op
DataRbacTestUserHasRoleDev                          229 ± 0%
DataRbacTestUserHasRoleNegative                     235 ± 0%
```

If a change is later introduced that alters performance, run again:

```bash
opa test -v --bench --count 10 --format gobench ./rbac.rego ./rbac_test.rego | tee ./new.txt
```

```
BenchmarkDataRbacTestUserHasRoleDev    27415      43671 ns/op      39301 timer_rego_query_eval_ns/op    17201 B/op      379 allocs/op
BenchmarkDataRbacTestUserHasRoleNegative    27583      44743 ns/op      40152 timer_rego_query_eval_ns/op    17369 B/op      385 allocs/op
--------------------------------------------------------------------------------
PASS: 2/2
```

(Repeated 10 times)

Compare the results via:

```bash
benchstat ./old.txt ./new.txt
```

```
name                             old time/op                      new time/op                      delta
DataRbacTestUserHasRoleDev                           29.8µs ±18%                      47.4µs ±15%  +59.06%  (p=0.000 n=9+10)
DataRbacTestUserHasRoleNegative                      32.0µs ±35%                      47.1µs ±14%  +47.48%  (p=0.000 n=10+9)

name                             old timer_rego_query_eval_ns/op  new timer_rego_query_eval_ns/op  delta
DataRbacTestUserHasRoleDev                            25.0k ±18%                       42.6k ±15%  +70.51%  (p=0.000 n=9+10)
DataRbacTestUserHasRoleNegative                       26.7k ±35%                       42.3k ±14%  +58.15%  (p=0.000 n=10+9)

name                             old alloc/op                     new alloc/op                     delta
DataRbacTestUserHasRoleDev                           12.3kB ± 0%                      17.2kB ± 0%  +39.81%  (p=0.000 n=10+10)
DataRbacTestUserHasRoleNegative                      12.5kB ± 0%                      17.4kB ± 0%  +39.28%  (p=0.000 n=10+10)

name                             old allocs/op                    new allocs/op                    delta
DataRbacTestUserHasRoleDev                              229 ± 0%                         379 ± 0%  +65.50%  (p=0.000 n=10+10)
DataRbacTestUserHasRoleNegative                         235 ± 0%                         385 ± 0%  +63.83%  (p=0.000 n=10+10)
```

This gives clear feedback that the evaluations have slowed down considerably by looking at the `delta`

> Note that for [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) you will want to run with `--count` to
> repeat the benchmarks a number of times (5-10 is usually enough). The tool requires several data points else the `p`
> value will not show meaningful changes and the `delta` will be `~`.

## Resource Utilization

Policy evaluation is typically CPU-bound unless the policies have to pull additional
data on-the-fly using built-in functions like `http.send()` (in which case evaluation
likely becomes I/O-bound.) Policy evaluation is currently single-threaded. If you
are embedding OPA as a library, it is your responsibility to dispatch concurrent queries
to different Goroutines/threads. If you are running the OPA server, it will parallelize
concurrent requests and use as many cores as possible. You can limit the number of
cores that OPA can consume by setting the [`GOMAXPROCS`](https://pkg.go.dev/runtime)
environment variable. Since Go 1.25, OPA auto-detects the cgroup CPU quota and sets
`GOMAXPROCS` accordingly, with a minimum of 2. For containers with very low CPU
limits, if setting `GOMAXPROCS=1`, benchmark OPA's memory and GC performance to
ensure your latency requirements are met.

Memory usage scales with the size of the policy (i.e., Rego) and data (e.g., JSON) that you
load into OPA. Raw JSON data loaded into OPA uses approximately 20x more memory compared to the
same data stored in a compact, serialized format (e.g., on disk). This increased
memory usage is due to the need to load the JSON data into Go data structures like maps,
slices, and strings so that it can be evaluated. For example, if you load 8MB worth of
JSON data representing 100,000 permission objects specifying subject/action/resource triplets,
OPA would consume approximately 160MB of RAM.

Memory usage also scales linearly with the number of rules loaded into OPA. For example,
loading 10,000 rules that implement an ACL-style authorization policy consumes approximately
130MB of RAM while 100,000 rules implementing the same policy (but with 10x more tuples to check)
consumes approximately 1.1GB of RAM.

These estimates describe the memory needed to keep policies and data loaded, rather than
peak memory usage during bundle updates. When applying a snapshot bundle, OPA prepares
the new data and compiles the new policies while the previous state is still active.
This can temporarily increase memory usage above the steady-state level. Account for
this peak when setting memory limits, and measure representative bundle updates while
OPA is serving queries.

The [in-memory store read optimization](#in-memory-store-read-optimization) also affects
memory usage and update costs: precomputing AST values increases the store's memory
footprint and write cost, while avoiding repeated conversions during policy evaluation.
Measure updates with the store configuration you intend to use.

By default, OPA stores policy and data in-memory. OPA's disk storage feature allows policy and data to be stored on disk. See [this](./storage/#disk) for more details.

Memory usage depends on your specific policies, data, and request load. Benchmark
OPA with [`opa bench`](#benchmarking-queries) to determine the memory needed for your
deployment. When running OPA in a container with a hard memory limit, set the
[`GOMEMLIMIT`](https://pkg.go.dev/runtime) environment variable to a value slightly
below that limit. `GOMEMLIMIT` is a soft cap the Go garbage collector treats as a
target. Without it set, the heap can grow to roughly twice the live heap before GC
runs (the `GOGC=100` default). When OPA holds a large amount of data, that permanent
heap can be a significant fraction of the memory limit, and the doubling can cause an
Out Of Memory (OOM) kill before GC catches up. Setting `GOMEMLIMIT` too close to the live heap has the
opposite cost. The GC runs more often, increasing CPU usage and request latency. The
right value is a tradeoff for your workload. See the
[Kubernetes deployment guide](./deploy/k8s) for an example.

## Optimization Levels

The `--optimize` (or `-O`) flag on the `opa build` command controls how bundles are optimized.

> Optimization applies partial evaluation to precompute _known_ values in the policy. The goal of
> partial evaluation is to convert non-linear-time policies into linear-time policies.

By specifying the `--optimize` flag, users can control how much time and resources are spent
attempting to optimize the bundle. Generally, higher optimization levels require more time
and resources. Currently, OPA supports three optimization levels. The exact optimizations applied
in each level may change over time.

### -O=0 (default)

By default optimizations are disabled.

### -O=1 (recommended)

Policies are partially evaluated. Rules that DO NOT depend on unknowns (directly or indirectly) are
evaluated and the virtual documents they produce are inlined into call sites. Virtual documents that
are required at evaluation time are not inlined. For example, if a base or virtual document is
targeted by a `with` statement in the policy, the document will not be inlined.

Rules that depend on unknowns (directly or indirectly) are also partially evaluated however the
virtual documents they produce ARE NOT inlined into call sites. The output policy should be structurally
similar to the input policy.

The `opa build` automatically marks the `input` document as unknown. In addition to the `input` document,
if `opa build` is invoked with the `-b`/`--bundle` flag, any `data` references NOT prefixed by the
`.manifest` roots are also marked as unknown.

### -O=2 (aggressive)

Same as `-O=1` except virtual documents produced by rules that depend on unknowns may be inlined
into call sites. In addition, more aggressive inlining is applied within rules. This includes
[copy propagation](https://en.wikipedia.org/wiki/Copy_propagation) and inlining of certain negated
statements that would otherwise generate support rules.

Rulesets whose definitions or iterations depend on unknowns and can produce conflicting values
(such as complete or partial-object rules with differing values) are kept as support rules rather
than inlined so runtime conflict detection (`eval_conflict_error`) matches `-O=0` and `-O=1`.

> **Note on direct partial evaluation (`opa eval --partial` and the Compile API)**: Partial
> evaluation evaluates each rule definition independently and does not check for runtime conflicts
> across rule definitions unless inlining is disabled for those rules.

## Storage Optimization

### In-Memory Store Read Optimization

During normal operation, data values read from storage are converted to an AST representation that is used during policy evaluation.
This conversion can be expensive both in execution time and in memory usage, especially for large data values.
Large arrays are affected the most: objects are converted lazily, key by key, as they're accessed, but an array is converted in full as soon as it's referenced.
Even an expression that only checks whether the array is defined, like `data.feeds` in a rule body, pays the full conversion cost on every evaluation.
The default in-memory store can be configured to optimize for read speed by precomputing the AST representation of data values during storage write operations.
This removes the time spent converting raw data values to AST during policy evaluation, improving performance.

The memory footprint of the store will increase, as processed AST values generally take up more space in memory than the corresponding raw data values, but overall memory usage of OPA might remain more stable over time, as pre-converted data is shared across evaluations and isn't recomputed for each evaluation, which can cause spikes in memory usage.
Storage write operations will be slower due to the additional processing required to precompute the AST representation of data values. This can impact startup time and bundle loading/updates, especially for large data values.

This feature can be enabled for `opa run`, `opa eval`, and `opa bench` by setting the `--optimize-store-for-read-speed` flag.

Users are recommended to do performance testing to determine the optimal configuration for their use case.

## Key Takeaways

For high-performance use cases:

- Write your policies to minimize iteration and search.
  - Use objects instead of arrays when you have a unique identifier for the elements of the array.
  - Consider [partial-evaluation](/blog/partial-evaluation-162750eaf422) to compile non-linear policies to linear policies.
- Write your policies with indexed statements so that [rule-indexing](/blog/optimizing-opa-rule-indexing-59f03f17caf3) is effective.
- Use the profiler to help identify portions of the policy that would benefit the most from improved performance.
- Use the benchmark tools to help get real world timing data and detect policy performance changes.
