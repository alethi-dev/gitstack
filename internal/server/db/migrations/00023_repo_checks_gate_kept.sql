-- repos.checks_gate_kept: the repo's required-check gate stays on after its
-- GitHub mirror is removed (docs/design/2026-10-03-connectors.md, Removing
-- the mirror). Without CI, a policy's required checks default to off
-- (checkpolicy.HasCI), so unlinking the mirror would have turned a gate on
-- GitHub-only checks off; once a mirror is cleared, the gate keeps failing
-- closed until the policy changes. SetRepoGitHubLink sets it when it
-- clears a mirroring link.
--
-- It only adds a column with a default. A build from before it never
-- reads it, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE repos ADD COLUMN checks_gate_kept boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE repos DROP COLUMN checks_gate_kept;
