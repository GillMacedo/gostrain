# 0001: One standard-library Go file in a skill

**Decision:** the tool is a single Go file with no dependencies, run with `go run`, bundled in a Claude Code skill.

**Why:** an agent can already reach a service and save scrapes with `curl`. What it lacks is a reliable way to turn the raw `go_*` and `process_*` values into rates and ratios and to know when the input can't be trusted. That is a pure function of a few files. A script does it, and `go run` is the whole install. An MCP server would add a binary and an npm package without giving the agent anything new.

**Alternatives:** an MCP server with the official Go SDK. It would make sense if agents needed this without a shell, which isn't the case, because taking the scrapes needs a shell anyway.
