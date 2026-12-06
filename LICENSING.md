# Licensing

Copyright 2026 Alethi LLC.

The GitStack server is licensed under the GNU Affero General Public License,
version 3 ([LICENSE](LICENSE)). `gs`, the command-line client, is licensed
under the Apache License, version 2.0 ([LICENSE-APACHE](LICENSE-APACHE)),
along with every package it is built from, and so is the reference check
agent in `contrib/check-agent`:

<!-- apache-paths: the test in cmd/gs/licensing_test.go reads this list -->
- `cmd/gs`
- `contrib/check-agent`
- `internal/autostack`
- `internal/buildinfo`
- `internal/gitcmd`
- `internal/gittest`
- `internal/gs`
- `internal/log`
- `internal/manifest`
- `internal/pathglob`
- `internal/policyscript`
- `internal/protocol`
- `internal/redact`
- `internal/releasetrust`
- `internal/revertplan`
- `internal/reviewid`
- `internal/stackref`
- `internal/tally`
- `internal/ulid`
- `release`
<!-- /apache-paths -->

Each path covers the folders under it. Everything else in this repository is
under the AGPL. The server is built from some of the Apache packages too,
which the AGPL allows.

Code in the Apache paths, tests included, can't import code outside them,
because `gs` would then include AGPL code. A test checks every import from
these paths, so a new one fails until its package is added here, under
Apache.

Contributions are accepted under the [CLA](CLA.md).

The licenses cover the code, not the GitStack name or logo; see
[TRADEMARKS.md](TRADEMARKS.md).
