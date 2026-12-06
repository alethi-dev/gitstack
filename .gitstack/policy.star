# GitStack's landing policy (docs/operations/landing-policy.md), read from
# main. Every check runs on the builder named gha, the GitHub Actions
# workflow .github/workflows/ci.yml, whose job names are these check names
# (docs/operations/required-checks.md, and the rollout in
# docs/operations/policy-star-rollout.md).

# Repo owners may land past the rules below; checks still gate.
OWNERS_BYPASS = True

# Each land's batch: one run on the stack's tip at its ready line, which
# counts for every review below it. lint also covers the UI format,
# typecheck and unit tests. git-probes, e2e (slow, browser) and vulncheck
# (live advisory DB, scheduled) stay off the land path.
PRE_LAND = ["build-and-test", "integration", "lint"]

# Main after each land: the pre-land checks again on the landed commit,
# where a red one reverts the land, plus the checks that run only on main.
# The deploy gate (cmd/proddeploy) ships a commit only once this run of
# ci.yml passed, so e2e and git-probes gate the deploy without reverting.
MAIN_ONLY = ["git-probes", "e2e"]

def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

def is_query(path):
    return path.startswith("internal/server/db/queries/") and path.endswith(".sql")

def ascii_only(line):
    return len(line) == len(list(line.codepoints()))

def review(r):
    reqs = [check(name, by = "gha") for name in PRE_LAND]

    # A contributor's lane lands only once its owner agreed to the CLA.
    if r.is_lane:
        reqs.append(signed("CLA.md"))

    # Solo-maintained: reviews land without an LGTM. When another writer
    # joins, add lgtms(1), and lgtms(1, by = HUMANS) for agent changes.

    for f in r.files:
        # A landed migration has already run somewhere; change the schema
        # with a new one.
        if f.status != "added" and (is_migration(f.path) or is_migration(f.old_path)):
            reqs.append(block("Migration changed", path = f.old_path or f.path, detail = "Migrations are append-only: add a new one instead."))

        # sqlc counts comment offsets in bytes, so multibyte text in a
        # query file breaks its generated code.
        if is_query(f.path) and not all([ascii_only(l) for l in f.diff().added_lines]):
            reqs.append(block("Query file not ASCII", path = f.path, detail = "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code."))

    if r.touches("internal/server/db/queries/*.sql"):
        new_migration = [f for f in r.files + r.stack_files if f.status == "added" and is_migration(f.path)]
        if not new_migration:
            reqs.append(warn("Queries changed, no new migration", detail = "No migration in this stack: check the schema already has what the queries need."))

    return reqs

def push(p):
    if p.kind != "base":
        return []
    reqs = [check(name, by = "gha", on_fail = "revert") for name in PRE_LAND]
    reqs += [check(name, by = "gha") for name in MAIN_ONLY]
    return reqs
