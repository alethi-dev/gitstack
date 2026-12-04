-- The hosted trial of private repos (docs/design/2026-10-31-open-source.md,
-- "Pricing"): a namespace on the free plan may push to its private repos
-- for 14 days from its first, then they are read-only until it pays or
-- makes them public. The row is the clock's start, written the first time
-- a private repo of the namespace is checked and never moved after.

-- +goose Up
CREATE TABLE private_trials (
    namespace  text COLLATE "C" PRIMARY KEY,
    started_at text COLLATE "C" NOT NULL
);

-- +goose Down
DROP TABLE private_trials;
