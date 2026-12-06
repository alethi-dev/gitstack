-- A finding's dismissal remembers the code it dismissed
-- (docs/design/2026-12-05-policy-star-checks.md, Findings): a fingerprint
-- of the flagged line (its path and text at the tip of the patchset it
-- was dismissed on). The dismissal carries over by finding key only while
-- that line is unchanged; once the code on the flagged line changes, the
-- finding is open again. '' for a finding with no line, whose dismissal
-- always carries over.
--
-- A dismissal also says what kind it is, a preset the dismisser picks
-- (dismissed_as: false_positive, accepted_risk or fixed_elsewhere); its
-- reason is optional text beside it.
--
-- It adds two columns with defaults. A build from before it never reads
-- it, so it runs safely beside this schema.

-- +goose Up
ALTER TABLE finding_dismissals ADD COLUMN line_fingerprint text COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE finding_dismissals ADD COLUMN dismissed_as text COLLATE "C" NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE finding_dismissals DROP COLUMN dismissed_as;
ALTER TABLE finding_dismissals DROP COLUMN line_fingerprint;
