# Pending protobuf release notes

- `sint32` decoding now ignores varint bits above the 32-bit wire width before
  applying ZigZag, matching the official protobuf runtime for packed and
  unpacked values. Existing schemas and encoded data need no changes.
