package ast

type (
	// Int64er represents types that potentially provide an int64 value.
	Int64er interface {
		Int64() (int64, bool)
	}
	// Float64er represents types that potentially provide a float64 value.
	Float64er interface {
		Float64() (float64, bool)
	}
	// Numeric represents a numeric AST [Value] type.
	Numeric interface {
		Value
		Int64er
		Float64er
		Equal(Value) bool
	}
)
