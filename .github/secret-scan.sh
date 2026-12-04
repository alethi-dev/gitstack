#!/usr/bin/env bash
# The secret scan CI's lint job runs: gitleaks over every tracked file, on
# its default rules and the allowlist in .gitleaks.toml. The files go to
# the container on stdin, so nothing untracked (build output, a local
# sandbox's state) is scanned. Needs Docker; run it from the repo root.
set -euo pipefail
git ls-files -z | tar --null -T - -cf - |
	docker run --rm -i --entrypoint sh zricethezav/gitleaks:v8.24.0 -c \
		'mkdir /tmp/repo && tar -x -C /tmp/repo && cd /tmp/repo && gitleaks dir . --config .gitleaks.toml --redact --no-banner'
