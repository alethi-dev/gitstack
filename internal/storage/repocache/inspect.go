package repocache

// ParsePackKey splits a bucket key of a pack file,
// repos/<repo id>/packs/<file>.pack or .idx, into the repo id and the
// pack's file name (what repo_packs.file holds). ok is false for any other
// key. Operator tools use it to match bucket files to their rows.
func ParsePackKey(key string) (repo, file string, ok bool) { return parsePackKey(key) }
