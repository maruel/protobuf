package protobuf

import (
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Describe returns the proto3 schema for the given named Go struct types and
// every message they reference. Message names must be unique across the
// description. With no roots, Describe returns an empty description.
func Describe(ts ...reflect.Type) (*Description, error) {
	d := &Description{}
	seen := make(map[string]reflect.Type)
	for _, t := range ts {
		if t == nil {
			return nil, errors.New("protobuf: nil message type")
		}
		m, err := messageFor(t)
		if err != nil {
			return nil, err
		}
		if err := d.collect(m, seen); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// Description is an immutable proto3 schema for a set of Go types.
type Description struct {
	messages []*message
}

// Messages visits each message once in depth-first order, starting with the
// supplied roots and following references in protobuf field number order.
func (d *Description) Messages() iter.Seq[MessageDescription] {
	return func(yield func(MessageDescription) bool) {
		for _, m := range d.messages {
			if !yield(MessageDescription{Type: m.typ, message: m}) {
				return
			}
		}
	}
}

// Proto3 returns a standalone proto3 file for the described messages.
func (d *Description) Proto3() string {
	var b strings.Builder
	b.WriteString("syntax = \"proto3\";\n")
	for m := range d.Messages() {
		fmt.Fprintf(&b, "\nmessage %s {\n", m.Type.Name())
		for f := range m.Fields() {
			b.WriteString("  ")
			switch {
			case f.Repeated:
				b.WriteString("repeated ")
			case f.Optional:
				b.WriteString("optional ")
			}
			typ := f.Kind.String()
			if f.MessageType != nil {
				typ = "." + f.MessageType.Name()
			}
			fmt.Fprintf(&b, "%s %s = %d;\n", typ, f.Name, f.Number)
		}
		b.WriteString("}\n")
	}
	return b.String()
}

func (d *Description) collect(m *message, seen map[string]reflect.Type) error {
	name := m.typ.Name()
	if t := seen[name]; t != nil {
		if t != m.typ {
			return fmt.Errorf("protobuf: %v and %v share message name %q", t, m.typ, name)
		}
		return nil
	}
	seen[name] = m.typ
	d.messages = append(d.messages, m)
	for i := range m.fields {
		if ref := m.fields[i].message; ref != nil {
			if err := d.collect(ref, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// MessageDescription describes one message in a [Description].
type MessageDescription struct {
	// Type is the named Go struct. Its name is also the protobuf message name.
	Type reflect.Type // Immutable

	message *message
}

// Fields visits the message's fields in protobuf field number order.
func (m *MessageDescription) Fields() iter.Seq[FieldDescription] {
	return func(yield func(FieldDescription) bool) {
		for i := range m.message.fields {
			f := &m.message.fields[i]
			d := FieldDescription{
				Index:    f.index,
				Name:     f.name,
				Number:   f.number,
				Kind:     f.kind,
				Optional: f.optional,
				Repeated: f.repeated,
			}
			if f.message != nil {
				d.MessageType = f.message.typ
			}
			if !yield(d) {
				return
			}
		}
	}
}

// FieldDescription is a copy of the schema metadata for one protobuf field.
type FieldDescription struct {
	// Index is the field's index in the Go struct.
	Index int
	// Name is the protobuf field name.
	Name string
	// Number is the protobuf field number.
	Number protowire.Number
	// Kind is the proto3 field type, or the element type for repeated fields.
	Kind protoreflect.Kind
	// Optional reports whether the proto3 declaration uses the optional keyword.
	Optional bool
	// Repeated reports whether the field has repeated cardinality.
	Repeated bool
	// MessageType is the referenced named Go struct, or nil for a scalar field.
	MessageType reflect.Type
}
