package fragment

import "github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"

// Object is a key-order-preserving JSON object.
type Object = harnessfragment.Object

func NewObject() *Object { return harnessfragment.NewObject() }

// ParseObject parses a JSON document whose top level must be an object.
func ParseObject(data []byte) (*Object, error) { return harnessfragment.ParseObject(data) }

// Obj builds an object from alternating key, value arguments.
func Obj(kv ...any) *Object { return harnessfragment.Obj(kv...) }
