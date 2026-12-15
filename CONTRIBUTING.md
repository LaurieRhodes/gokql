# Contributing to gokql

Bug reports, differences from Azure Data Explorer and pull requests
are welcome.

## Reporting a problem

- **A result that differs from ADX** and is not listed in
  [compatibility](docs/compatibility.md) is a bug. Open an issue with
  the query, gokql's output, and ADX's (or the Kusto emulator's)
  output.
- **Anything else**: the command you ran, what you expected, what
  happened, and the output of `gokql -version`.
- **Security problems**: see [SECURITY.md](SECURITY.md); please do not
  open a public issue.

## Changing the code

[AGENTS.md](AGENTS.md) is the working guide for people and coding
agents alike: how to build and test, the layout of the repository, and
the rules every change follows. In short:

```bash
go build -o gokql ./cmd/gokql
gofmt -l pkg cmd            # must print nothing
go vet ./...
go test ./... -race -count=1 -timeout 900s -skip TestPagePoolStress
```

- ADX semantics are the specification. Say in the test whether an
  expected result comes from Microsoft's documentation or the emulator.
- Documentation examples are run by the test suite, and the reference
  pages are generated from the engine. A change in behaviour needs the
  docs refreshed in the same pull request (`-update-docs`,
  `-update-reference`; see AGENTS.md).
- Add a line to [CHANGELOG.md](CHANGELOG.md) under "Unreleased" for
  anything a user would notice.

[Architecture](docs/dev/architecture.md) explains how a query flows
through the parser, engine and storage.
