-- The ready line of each stack (docs/design/2026-12-05-policy-star-checks.md,
-- The ready line): the reviews at or below the line are ready, and a new
-- review starts above it. The row names the line's top ready review, not
-- a position, so a restack that moves reviews keeps what was ready; a
-- branch with no row, or a row with no num, has nothing ready.
--
-- lowered_from and lowered_at remember the line's last move down, so a
-- move back up moments later (an undo) puts the same reviews back without
-- notifying their reviewers again. A move that sets num clears them.
--
-- It adds a table. A build from before it never reads it, so it runs
-- safely beside this schema.

-- +goose Up
CREATE TABLE stack_ready_lines (
    repo_id      text NOT NULL,
    branch       text NOT NULL,                      -- the stack key, as stack_descriptions has it
    num          integer CHECK (num > 0),            -- R<num>, the top ready review; null for none
    updated_at   timestamptz NOT NULL,
    updated_by   text,                               -- null for a move the server made (a fold, an abandon)
    lowered_from integer CHECK (lowered_from > 0),   -- R<n>, the line before its last move down
    lowered_at   timestamptz,
    PRIMARY KEY (repo_id, branch)
);

-- +goose Down
DROP TABLE stack_ready_lines;
