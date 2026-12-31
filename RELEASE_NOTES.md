# Pending protobuf release notes

- Fields tagged with `text` use `encoding.TextAppender` when available to
  write directly into the protobuf buffer. Existing codecs and wire data
  need no changes.
- Fields tagged with `int64` or `text` now accept marshal methods with
  pointer receivers. Existing codecs need no changes. Pass a pointer to
  the message to avoid copying fields with pointer-only marshalers.
- Use the `message` field option with `MessageCodec` to encode a message
  defined in another .proto file. The codec supplies the fully qualified
  name, import path and payload encoding. Generated schemas import the
  definition automatically. Use a new field number when replacing a
  published scalar field with a message.
