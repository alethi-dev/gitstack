# GitStack's landing policy (docs/operations/landing-policy.md), read from
# main. Its checks are asked of the repo's one builder, GitHub Actions
# (docs/operations/required-checks.md).

def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

def is_query(path):
    return path.startswith("internal/server/db/queries/") and path.endswith(".sql")

def ascii_only(line):
    return len(line) == len(list(line.codepoints()))

def review(r):
    # Required checks, the GitHub check-run names .github/workflows/ci.yml
    # produces (one per job; lint also covers the UI format, typecheck and
    # unit tests). Judged on the batch boundary only: the top review of a
    # land, whose tip holds everything landing. vulncheck (scheduled, live
    # advisory DB) and e2e (slow, browser) stay non-blocking.
    reqs = [check("build-and-test"), check("integration"), check("lint")]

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
