package test

object_on_right if {
	some v in {
		# Comment inside the object.
		"a": 1,
	}
	v==1
}

object_on_left if {
	{
		# Comment inside the object.
		"a": 1,
	} in  input.objects
}

array_on_right if {
	some v in [
		# Comment inside the array.
		"a",
	]
	v!=""
}
