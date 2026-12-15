# Security policy

## Reporting a vulnerability

Please report security problems privately, through GitHub's
"Report a vulnerability" button on the repository's
[Security tab](https://github.com/LaurieRhodes/gokql/security), and
not in a public issue. Include the gokql version (`gokql -version`),
the command or query, and what it let you do.

Fixes are made on the latest release; older releases are not patched.

## What counts

gokql is a local engine, and its boundaries are described in the
[security guide](docs/guide/security.md). A way around any of them is
a vulnerability:

- a write succeeding against a database or session opened read-only;
- an outbound call (`http_request`, the `ai_*` plugins, `externaldata`)
  that the callout policy should have refused;
- a query served over HTTP reading local files or fetching URLs when
  the server's configuration does not allow it;
- the MCP server reaching a database that is not in its config, or
  writing to one marked `readonly`;
- memory corruption or a crash from a crafted query or data file.

These are documented behaviour and not vulnerabilities:

- `gokql -serve` has no authentication. It listens on this machine
  only by default; see [serving](docs/guide/serving.md) before exposing
  it further.
- From the command line, file sources (`csv()`, `json()`,
  `externaldata` and the rest) read any file the gokql process can.
  Run gokql as a user with suitably limited access when the queries
  are not your own.
