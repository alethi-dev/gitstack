-- issue_closes is the queue of calls core owes a tracker about a link
-- (docs/design/2026-11-24-issue-trackers.md): op says which. 'close' is a
-- completed stack's close, one per link and completion (the stack's
-- landed reviews, "R3,R4"), with the back-reference in done_json. 'link'
-- tells a tracker that hears of links (the HTTP kind) that a stack named
-- one of its issues: one per link, with an empty completion and the stack
-- (connect.Stack) in done_json. Both are delivered by the issue-close job,
-- with the same retries.
--
-- Every existing row is a close, which the default makes it. The check
-- ties op to completion, so issue_closes_once keeps one link call per
-- link and one close per link and completion.
--
-- It adds a column with a default and a check that every existing row
-- meets. A build from before it never reads op, and the rows it writes
-- (closes, with a completion) pass the check.

-- +goose Up
ALTER TABLE issue_closes ADD COLUMN op text COLLATE "C" NOT NULL DEFAULT 'close';
ALTER TABLE issue_closes ADD CONSTRAINT issue_closes_op
    CHECK ((op = 'close' AND completion <> '') OR (op = 'link' AND completion = ''));

-- +goose Down
DELETE FROM issue_closes WHERE op = 'link';
ALTER TABLE issue_closes DROP CONSTRAINT issue_closes_op;
ALTER TABLE issue_closes DROP COLUMN op;
