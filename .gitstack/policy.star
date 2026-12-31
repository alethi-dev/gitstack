# GitStack's landing policy (docs/operations/landing-policy.md), read from
# main. Every check runs on the builder named gha, the GitHub Actions
# workflow .github/workflows/ci.yml, whose job names are these check names
# (docs/operations/required-checks.md, and the rollout in
# docs/operations/policy-star-rollout.md).

# Repo owners may land past the rules below; checks still gate.
OWNERS_BYPASS = True

# Each land's batch: one run on the stack's tip at its ready line, which
# counts for every review below it and runs each check one of them asks for. lint also covers the UI format,
# typecheck and unit tests. git-probes, e2e (slow, browser) and vulncheck
# (live advisory DB, scheduled) stay off the land path.
PRE_LAND = ["build-and-test", "integration", "lint"]

# A review that changes only docs asks for less. lint stays, since its
# secret scan reads every file. Main runs every check after the land
# either way, except what .github/ci-scope.sh skips.
#
# Notes and runbooks: nothing builds or tests them.
DOCS_CHECKS = ["lint"]

# The site's pages, share cards and changelog are built into the server,
# and Go tests read them; the integration suite does not.
SITE_CHECKS = ["build-and-test", "lint"]
SITE_PATHS = (
    "marketing/content/",
    "marketing/public/og/",
    "marketing/public/assets/",
    "marketing/testdata/",
    "changelog/",
)

# Docs a Go test reads (the same list as tested_docs in ci-scope.sh).
TESTED_DOCS = ["docs/operations/storage.md", "LICENSING.md", "THIRD_PARTY_NOTICES.md"]

# Main after each land: the pre-land checks again on the landed commit,
# where a red one reverts the land, plus the checks that run only on main.
# The deploy gate (cmd/proddeploy) ships a commit only once this run of
# ci.yml passed, so e2e and git-probes gate the deploy without reverting.
MAIN_ONLY = ["git-probes", "e2e"]

def is_migration(path):
    return "/migrations/" in path and path.endswith(".sql")

def is_docs(path):
    if path in TESTED_DOCS:
        return False
    return path.startswith("docs/") or ("/" not in path and path.endswith(".md"))

def is_site(path):
    if path in TESTED_DOCS or path == "marketing/links.txt":
        return True
    return path.startswith(SITE_PATHS) and not path.endswith(".go")

# The checks a review needs before it lands. A rename counts at both paths,
# so moving code into docs/ is still a code change.
def pre_land(r):
    paths = [f.path for f in r.files] + [f.old_path for f in r.files if f.old_path]
    if not paths:
        return PRE_LAND
    if all([is_docs(p) for p in paths]):
        return DOCS_CHECKS
    if all([is_docs(p) or is_site(p) for p in paths]):
        return SITE_CHECKS
    return PRE_LAND

def is_query(path):
    return path.startswith("internal/server/db/queries/") and path.endswith(".sql")

def ascii_only(line):
    return len(line) == len(list(line.codepoints()))

# Repo owners and site admins land past block() without seeing it, and
# agents land with an owner's token, so for them a broken rule shows as a
# warning instead; a contributor's lane is stopped by it. When another
# writer joins, return block() here for every review.
def guard(r, message, path, detail):
    if r.is_lane:
        return block(message, path = path, detail = detail)
    return warn(message, path = path, detail = detail)

# Migrations already on the base branch that the stack, up to this review,
# changes, renames or deletes. One the stack added itself has not run
# anywhere yet, so the stack may still edit it.
def landed_migrations_changed(r):
    paths = set()
    for f in r.stack_files:
        if f.status in ("modified", "deleted") and is_migration(f.path):
            paths.add(f.path)
        elif f.status == "renamed" and is_migration(f.old_path):
            paths.add(f.old_path)
    return paths

def review(r):
    reqs = [check(name, by = "gha") for name in pre_land(r)]

    # The build production runs must keep working over the schema a
    # migration makes, since a rollback deploys it over that schema
    # (docs/operations/production.md, "Schema changes: expand, then
    # contract").
    if any([is_migration(f.path) or is_migration(f.old_path) for f in r.files]):
        reqs.append(check("migration-compat", by = "gha"))

    # A contributor's lane lands only once its owner agreed to the CLA.
    if r.is_lane:
        reqs.append(signed("CLA.md"))

    # Solo-maintained: reviews land without an LGTM. When another writer
    # joins, add lgtms(1), and lgtms(1, by = HUMANS) for agent changes.

    landed = None
    for f in r.files:
        # A landed migration has already run somewhere; change the schema
        # with a new one.
        if f.status != "added" and (is_migration(f.path) or is_migration(f.old_path)):
            if landed == None:
                landed = landed_migrations_changed(r)
            path = f.old_path or f.path
            if path in landed:
                reqs.append(guard(r, "Migration changed", path, "Migrations are append-only: add a new one instead."))

        # sqlc counts comment offsets in bytes, so multibyte text in a
        # query file breaks its generated code.
        if is_query(f.path) and not all([ascii_only(l) for l in f.diff().added_lines]):
            reqs.append(guard(r, "Query file not ASCII", f.path, "sqlc counts comment offsets in bytes, so multibyte text breaks its generated code."))

    return reqs

def push(p):
    if p.kind != "base":
        return []
    reqs = [check(name, by = "gha", on_fail = "revert") for name in PRE_LAND]
    reqs += [check(name, by = "gha") for name in MAIN_ONLY]
    return reqs
