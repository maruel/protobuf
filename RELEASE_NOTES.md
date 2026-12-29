# Pending protobuf release notes

- Fields tagged with `int64` or `text` now accept marshal methods with
  pointer receivers. Existing codecs need no changes. Pass a pointer to
  the message to avoid copying fields with pointer-only marshalers.
