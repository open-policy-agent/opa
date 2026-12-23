package p

foo(x) := input.foo if {
	input.foo == 3
} else := input.bar if input.bar in {
	"number",
	"string",
	"null",
}

bar := 1 if {
	input.foo == 3
} else := input.bar if input.bar in {
	"number", # a comment
	"string",
}

baz := 1 if {
	input.foo == 3
} else := input.bar if input.bar in {
	"a": 1,
	"b": 2,
}
