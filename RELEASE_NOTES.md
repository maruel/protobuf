# Pending protobuf release notes

- To retain unrecognized fields when reading and rewriting a message, add
  an exported `protobuf.UnknownFields` field tagged `protobuf:",unknown"` to
  each relevant struct. Decoding still discards them by default. Use
  `RawMessage.Unknown[T]()` to inspect unknown fields without decoding.
- Use `Describe` with reflected Go types to inspect the messages and fields
  of several roots and export a single proto3 file. Shared messages appear
  once. Use `Description.Schema` with `SchemaOptions` to set the protobuf
  package and reserve retired field numbers. `FieldDescription.Label` and
  `TypeName` expose the same declarations for other schema formats.
  Existing `Schema[T]()` calls keep their output.
- Use the `int64` tag option with `Int64Marshaler` and `Int64Unmarshaler`,
  or `text` with Go's text codecs. Existing tags keep their wire format.
  Assign a new field number when changing a released field's wire type.
- Set `Reader.MaxRecordSize` to reject oversized frames after reading the
  length prefix. The default limit remains 2 GiB minus one byte. After a
  size error, stop reading or reposition at a known record boundary.
- Encoding custom `int64` fields and decoding repeated fields allocate less.
  Upgrade by updating the module version.
