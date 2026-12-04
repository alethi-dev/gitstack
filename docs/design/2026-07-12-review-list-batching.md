# Review listing: batched reads and latency targets

Issue: #142

## Problem

`store.ListReviews` enumerated every `refs/gitstack/reviews/R<n>/meta` ref
and launched two git subprocesses per review (`rev-parse` for the blob SHA,
`cat-file -p` for the body) before applying any filter — `2N + 1` processes
per call. The helper sits on the repo home page, the reviews list API,
landing, automerge, and webhook paths, so latency and process churn grew
linearly with a repository's accumulated landed/abandoned history even when
the caller wanted one branch or one status.

## Approach

`ListReviews` now costs exactly **two subprocesses regardless of review
count**:

1. `git for-each-ref --format='%(objectname) %(refname)' refs/gitstack/reviews/`
   maps every meta ref to its blob SHA.
2. One `git cat-file --batch` process streams every candidate body; requests
   are fed from a goroutine so the pipes cannot deadlock.

Filtering is applied as the stream is consumed: a body is first decoded into
a four-field header (`repo`, `branch_name`, `author_ulid`, `status`); only
bodies that pass the filter get the full strict decode, so the patchset bulk
of unrelated reviews is never unmarshaled. Call sites that need only review
IDs (allocation probing, comment-owner scans) use `ListReviewIDs`, which
answers from the `for-each-ref` alone — no bodies are read at all.

Git remains the authoritative review store: every call re-reads the refs and
blobs; there is no cache that can go stale.

## Benchmarks

`BenchmarkListReviews` in `internal/server/review/store/reviewstore_bench_test.go`
seeds representative repositories — 100 / 1,000 / 5,000 reviews, 90% landed
history, 4-review stacks, 3 patchsets per review — and measures the three
production filter shapes: unfiltered (`all`), repo-wide open (`open`, the
repo-home shape), and branch+open (`branch_open`, the review-page /
landing / automerge shape).

Run it with:

```
go test ./internal/server/review/store/ -bench BenchmarkListReviews -benchtime 10x -run '^$'
```

Apple M1 Pro (shared with other workloads), macOS, git 2.39:

| shape / reviews | before (per op) | after (per op) | speedup |
|---|---|---|---|
| all / 100 | 1.82 s | 30.8 ms | 59x |
| open / 100 | 1.94 s | 28.1 ms | 69x |
| branch_open / 100 | 2.19 s | 28.8 ms | 76x |
| all / 1,000 | 22.6 s | 143 ms | 158x |
| open / 1,000 | 24.0 s | 134 ms | 179x |
| branch_open / 1,000 | 21.6 s | 131 ms | 165x |
| all / 5,000 | 98.1 s | 623 ms | 158x |
| open / 5,000 | 106.3 s | 641 ms | 166x |
| branch_open / 5,000 | 91.8 s | 680 ms | 135x |

Allocations drop with the filter as well (branch_open / 5,000: 263 MB and
1.59 M allocs per op before, 18 MB and 76 K after), since unrelated bodies
never get a full decode. Residual time is linear in total blob bytes (one
streamed cat-file read plus one JSON scan per body), with a per-review cost
of roughly 130 µs instead of two ~10 ms process spawns.

## Latency targets

Regression budgets for the two endpoints the issue calls out, at up to
5,000 accumulated reviews on hardware comparable to the benchmark machine:

- **`store.ListReviews`** (any filter shape): under **250 ms** at 1,000
  reviews and under **1 s** at 5,000 reviews.
- **Reviews list** (`GET /api/repos/{ns}/{name}/reviews`): end-to-end p95
  under **1 s** for a 5,000-review repository.
- **Repository home** (`ui/server` repos page): each per-repo open-review
  listing under **250 ms** at 1,000 reviews; the page performs one listing
  per readable repo, so its aggregate listing budget is that per-repo cost
  times readable-repo count, not review count.

If `BenchmarkListReviews` shows a shape scaling super-linearly with review
count, a listing exceeding the budgets above, or any implementation change
reintroducing per-review subprocesses (cost growing by ~2 processes per
accumulated review), treat it as a regression of #142.
