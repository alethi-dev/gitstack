-- Whether a push came from an agent's token (gs login --agent,
-- docs/design/2026-12-03-policy-star.md, Agent tokens): the push log row
-- keeps it from pre-receive (store.Push.PusherAgent), and the patchsets
-- the push allocates carry it (store.Patchset.PushedByAgent). false on
-- every row from before.
--
-- It adds two columns with defaults. A build from before it never reads
-- them, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE review_pushes ADD COLUMN pusher_agent boolean NOT NULL DEFAULT false;
ALTER TABLE review_patchsets ADD COLUMN pushed_by_agent boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE review_patchsets DROP COLUMN pushed_by_agent;
ALTER TABLE review_pushes DROP COLUMN pusher_agent;
