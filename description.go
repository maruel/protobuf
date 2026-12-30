package protobuf

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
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

// SchemaOptions controls the proto3 declarations emitted by [Description.Schema].
// The zero value omits the package and all reservations.
type SchemaOptions struct {
	// Package is a dot-separated protobuf package name. Empty omits the package.
	Package string
	// Reserved lists retired field numbers by Go message type. The message
	// must be part of the description. Numbers must be unique within that
	// message and must not be in use. Schema does not modify these slices.
	Reserved map[reflect.Type][]int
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

// Schema returns a standalone proto3 file with the specified package and
// field reservations. Invalid options return an empty string and an error.
func (d *Description) Schema(opts SchemaOptions) (string, error) {
	var b strings.Builder
	b.WriteString("syntax = \"proto3\";\n")
	if opts.Package != "" {
		if !protoreflect.FullName(opts.Package).IsValid() {
			return "", fmt.Errorf("protobuf: invalid package name %q", opts.Package)
		}
		fmt.Fprintf(&b, "\npackage %s;\n", opts.Package)
	}
	for t := range opts.Reserved {
		if !slices.ContainsFunc(d.messages, func(m *message) bool { return m.typ == t }) {
			return "", fmt.Errorf("protobuf: reserved numbers for unknown protobuf message %v", t)
		}
	}
	imports := make(map[string]string)
	for _, m := range d.messages {
		for i := range m.fields {
			if ref := m.fields[i].imported; ref != nil {
				if path, ok := imports[ref.name]; ok && path != ref.path {
					return "", fmt.Errorf("protobuf: conflicting imports for %s: %q and %q", ref.name, path, ref.path)
				}
				imports[ref.name] = ref.path
			}
		}
	}
	if len(imports) != 0 {
		b.WriteByte('\n')
		for _, path := range slices.Compact(slices.Sorted(maps.Values(imports))) {
			fmt.Fprintf(&b, "import %q;\n", path)
		}
	}
	for m := range d.Messages() {
		name := protoreflect.FullName(opts.Package).Append(protoreflect.Name(m.Type.Name()))
		if path, ok := imports[string(name)]; ok {
			return "", fmt.Errorf("protobuf: local message %s conflicts with import %q", name, path)
		}
		fmt.Fprintf(&b, "\nmessage %s {\n", m.Type.Name())
		if numbers := opts.Reserved[m.Type]; len(numbers) != 0 {
			b.WriteString("  reserved ")
			sorted := slices.Sorted(slices.Values(numbers))
			for i, n := range sorted {
				if n < 1 || n > int(protowire.MaxValidNumber) || i > 0 && sorted[i-1] == n {
					return "", fmt.Errorf("protobuf: %v: invalid or duplicate reserved number %d", m.Type, n)
				}
				if f := m.message.fieldForNumber(protowire.Number(n)); f != nil {
					return "", fmt.Errorf("protobuf: %v: field %s uses reserved number %d", m.Type, f.name, n)
				}
				if i != 0 {
					b.WriteString(", ")
				}
				fmt.Fprint(&b, n)
			}
			b.WriteString(";\n")
		}
		for f := range m.Fields() {
			b.WriteString("  ")
			if label := f.Label(); label != "" {
				b.WriteString(label)
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "%s %s = %d;\n", f.TypeName(opts.Package), f.Name, f.Number)
		}
		b.WriteString("}\n")
	}
	return b.String(), nil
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
			} else if f.imported != nil {
				d.ImportedName = f.imported.name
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
	// MessageType is the referenced named Go struct, or nil for scalars
	// and imported messages.
	MessageType reflect.Type

	// ImportedName is the fully qualified name without a leading dot for
	// an imported message. It is empty for local messages and scalars.
	ImportedName string
}

// Label returns the proto3 field label, or an empty string for an unlabeled field.
func (f *FieldDescription) Label() string {
	switch {
	case f.Repeated:
		return "repeated"
	case f.Optional:
		return "optional"
	default:
		return ""
	}
}

// TypeName returns the proto3 scalar name, an absolute reference to an imported
// message, or an absolute reference in the given protobuf package. Pass an empty
// package for a package-less file.
func (f *FieldDescription) TypeName(pkg string) string {
	if f.ImportedName != "" {
		return "." + f.ImportedName
	}
	if f.MessageType == nil {
		return f.Kind.String()
	}
	if pkg == "" {
		return "." + f.MessageType.Name()
	}
	return "." + pkg + "." + f.MessageType.Name()
}
