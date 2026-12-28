package example

violation contains {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}

p := {"msg": msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}

violation_set contains {msg} if {
	input.a[msg]
} {
	# second case
	input.b[msg]
}
