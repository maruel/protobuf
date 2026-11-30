# Pending protobuf release notes

- Encode and decode proto3 messages using tagged Go structs. Export the matching
  proto3 definition with `Schema[T]()`. The module requires Go 1.27.
- Read and write length-delimited records with `Reader` and `Writer`. Use
  `RawMessage.Iter` to inspect wire fields or `DecodeField` to decode a single field.
- Use `page.Reader` and `page.Writer` for independently compressed Zstandard pages.
  The `page.StreamReader` and `page.StreamWriter` adapters let records span pages.
