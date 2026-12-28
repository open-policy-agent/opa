package example

violation[{"msg": msg}] {
	msg := input.a
} {
	# second case
	msg := input.b
}
