# 0002: Refuse input that can't be trusted

**Decision:** any scrape that is empty, garbled, cut off, from another process, or with impossible values exits 2 with a message and no report, with or without `--fail`.

**Why:** the dangerous answer during an incident is "no strain found" for the wrong reason. Earlier tools in this family reported an unreadable input as all clear. A real case came up while building this one: a service out of file descriptors still served a scrape, but its process metrics were missing, which a lenient tool would have read as "file descriptors not checked".

**Consequence:** a scrape cut off after the last `go_` and `process_` line is accepted, because everything gostrain reads is whole and the result is the same. The tests check that.
