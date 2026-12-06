-- Schema changes sqlc applies after the migrations, for the generated
-- code only. goose never runs this file (it is not in migrations/), so
-- the database keeps what it drops: the generated queries stop reading
-- it while the build before them, which still reads it, keeps working.
-- The migration that drops them for real deploys after this code has been
-- live, takes its statements out of here, and deletes this file (and its
-- line in sqlc.yaml) once it holds none.
--
-- repos.checks_gate_kept: nothing has set or read it since policy.star
-- decides required checks; only SELECT * read it.
ALTER TABLE repos DROP COLUMN checks_gate_kept;

-- ci_build_requests: the legacy build queue. Nothing has written it since
-- builders run only what policy.star asks for, and no query reads it.
DROP TABLE ci_build_requests;
