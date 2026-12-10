# 0003: Read saved scrapes, not a Prometheus server

**Decision:** gostrain reads `/metrics` files, not PromQL results.

**Why:** many teams have the metrics exposed but no runtime dashboard, and in an incident the fastest data is a few `curl` calls to one pod. Files also make the tool testable offline with real output. The cost is that `--interval` has to be given, and that only the time the scrapes span is covered.

**Later:** reading a Prometheus range query result is on the roadmap, as an extra input format.
