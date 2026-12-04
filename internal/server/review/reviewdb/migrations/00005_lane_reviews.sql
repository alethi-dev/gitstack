-- The reviews on contributors' lanes, by lane owner, for "the repos I
-- contribute to" across repos (LaneRepos). A lane's stack key is
-- @<owner ulid>/<branch>, so its first path segment names the owner; owner
-- branches never start with "@" and stay out of the index.
--
-- Numbered 00005: 00003 and 00004 are the review columns split, on main.

-- +goose Up
CREATE INDEX reviews_by_lane_owner ON reviews ((split_part(branch, '/', 1))) WHERE branch LIKE '@%';

-- +goose Down
DROP INDEX reviews_by_lane_owner;
