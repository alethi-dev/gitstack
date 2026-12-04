---
title: Writing a tracker
description: Show issues from any tracker in a repo's Issues tab, link them with --fixes and close them on land, through a small HTTP adapter you run.
section: guides
date: 2026-11-29
tags: [issues, webhooks, api]
slug: writing-a-tracker
---

# Writing a tracker

A repo's Issues tab lists GitStack's own issues and GitHub's. Any other
tracker connects through an **adapter**: a small HTTPS service you run that
answers four calls from GitStack and translates them to your tracker. Its
issues then show in the same list with their tracker's name on each row,
`gs review create --fixes ENG-12` links one to a stack, and the issue
closes when the stack lands.

GitStack doesn't copy an outside tracker's issues. It asks the adapter
each time a list or an issue page needs them, and links out to the tracker
for the description and comments. Issues are filed in the tracker itself.

## Connect an adapter

1. Open the repository's **Settings**, then **Issues**.
2. Under **Connect an HTTP tracker**, fill in:
   - **Name**, how the issue list labels its issues, such as `Linear`.
   - **Prefix**, what its references start with, such as `ENG-`. The
     part after the prefix is the issue's **key**, which is what GitStack
     sends the adapter: `ENG-12` sends `12`.
   - **Adapter URL**, the HTTPS address GitStack posts to.
   - **Key pattern**, a regular expression the key matches whole, such
     as `[0-9]+`. A push whose `--fixes` names a key it doesn't match is
     refused.
3. Press **Connect**, copy the **Signing secret** from the tracker's card,
   and give it to your adapter.
4. Press **Check**. GitStack asks the adapter for one issue and says
   whether it answered.

The prefix, its aliases and who sees the tracker's issues are set on the
same card, as for every tracker (see [Issues](/docs/issues)). On a public
repo, an outside tracker's issues show only to people with write until you
set **Visible to** to **Everyone**.

To link issues of two teams that number separately (`ENG-12` and
`OPS-12`), connect the adapter twice, once per prefix, with the team in
the URL (`https://tracker.example.com/gitstack?team=ENG`).

## Calls

Every call is a `POST` of JSON to the adapter URL, one operation per call,
with these headers:

| Header | Value |
| --- | --- |
| `Content-Type` | `application/json` |
| `User-Agent` | `GitStack-Tracker` |
| `X-GitStack-Event` | The `op` field |
| `X-GitStack-Delivery` | The `delivery` field |
| `X-GitStack-Signature` | `t=<unix seconds>,v1=<hex>` (see [Verify the signature](#verify-the-signature)) |

Every body has these fields:

| Field | Meaning |
| --- | --- |
| `op` | `list`, `lookup`, `link` or `close`. |
| `delivery` | The call's id. A `link` or `close` keeps it on every attempt. |
| `repo` | The repository, `<namespace>/<name>`. |
| `repo_url` | The repository's page on GitStack. |
| `integration` | The tracker's id on GitStack. |

| `op` | GitStack sends | Answer with | Time limit |
| --- | --- | --- | --- |
| `list` | Filters, a cursor and a limit | A page of issues, the next cursor, counts if you have them | 2 seconds |
| `lookup` | Keys | The issues you have | 2 seconds |
| `link` | A key and the stack that names it | Any `2xx` | 10 seconds |
| `close` | A key, the stack and its landed reviews | Any `2xx` | 10 seconds |

### list

Asked for each page of the Issues tab, and for its counts.

```json
{
  "op": "list",
  "delivery": "01JDZ3C3W8M0Q2Y9TSP5N7K4HB",
  "repo": "acme/api",
  "repo_url": "https://gitstack.sh/acme/api",
  "integration": "01JDZ2V8B3X1H6R0T4K7M9P2QA",
  "state": "open",
  "title": "refund",
  "cursor": "25",
  "limit": 25
}
```

| Field | Meaning |
| --- | --- |
| `state` | `open` or `closed`. Absent: both. |
| `title` | Keep the issues whose title contains it, ignoring case. |
| `label` | Keep the issues with a label of that name, ignoring case. |
| `author` | Keep the issues filed by that person, ignoring case. |
| `only_keys`, `keys` | When `only_keys` is `true`, keep only the issues in `keys`. |
| `cursor` | Your `next` from the page before. Absent on the first page. |
| `limit` | The most issues to answer, at most 100. |

Answer with the page, newest update first:

```json
{
  "issues": [
    {
      "key": "12",
      "title": "Refunds round the wrong way on JPY",
      "state": "open",
      "status": "In Progress",
      "labels": [{"name": "bug", "color": "d73a4a"}],
      "author": "robin",
      "updated_at": "2026-11-28T16:04:00Z",
      "url": "https://tracker.example.com/ENG-12"
    }
  ],
  "next": "50",
  "counts": {"open": 31, "closed": 140}
}
```

`next` is any string you can read back, at most 2048 bytes; leave it out
on the last page. `counts` is how many issues the filters match in each
state, ignoring `state`, `cursor` and `limit`. Leave it out when counting
is slow; the tabs then count the other trackers' issues only.

### lookup

Asked for an issue's page on GitStack, and by `gs issue show`.

```json
{"op": "lookup", "keys": ["12", "13"], "...": "..."}
```

Answer with the issues you have, in any order. Leave out a key you don't
have:

```json
{"issues": [{"key": "12", "title": "Refunds round the wrong way on JPY", "state": "open"}]}
```

### link

Sent once when a push first names an issue with `--fixes`. Nothing
should change the issue's state: a tracker that can show links, such as
an attachment, shows the stack.

```json
{
  "op": "link",
  "key": "12",
  "stack": {"branch": "fix-refunds", "review": "R24", "url": "https://gitstack.sh/acme/api/reviews/R24"},
  "...": "..."
}
```

`review` is the stack's top review when the push named the issue.

### close

Sent when the stack completes: every review landed or was abandoned, and
at least one landed. A fully abandoned stack closes nothing, and a revert
reopens nothing.

```json
{
  "op": "close",
  "key": "12",
  "stack": {"branch": "fix-refunds", "url": "https://gitstack.sh/acme/api/reviews/R25"},
  "landed": [
    {"review": "R24", "commit": "9f3e2d1c4b5a6d7e8f90a1b2c3d4e5f6a7b8c9d0", "url": "https://gitstack.sh/acme/api/reviews/R24"},
    {"review": "R25", "commit": "1b2c3d4e5f6a7b8c9d09f3e2d1c4b5a6d7e8f90a", "url": "https://gitstack.sh/acme/api/reviews/R25"}
  ],
  "message": "Closed by GitStack: stack `fix-refunds` is complete (every review landed or abandoned). Landed reviews: R24 (9f3e2d1c), R25 (1b2c3d4e).",
  "...": "..."
}
```

Close the issue as done. `message` is there for a tracker that takes a
comment. An issue that is already closed is not an error: answer `2xx`.

## Issues

| Field | Required | Meaning |
| --- | --- | --- |
| `key` | yes | The key, without the prefix. It must match the key pattern. |
| `title` | yes | One line. |
| `state` | yes | `open` or `closed`. |
| `status` | no | Your tracker's name for where it stands, such as `In Progress`. |
| `reason` | no | For a closed issue, `completed` or `not_planned`. |
| `labels` | no | Each `{"name", "color"}`, the color as six hex digits. |
| `assignees` | no | Names, as your tracker shows them. |
| `author` | no | Who filed it. |
| `comments` | no | How many comments it has. |
| `created_at`, `updated_at`, `closed_at` | no | RFC 3339 times. The list orders by `updated_at`. |
| `url` | no | The issue's page at your tracker, `http` or `https`. Its page on GitStack links to it. |

GitStack leaves out an issue whose key, title or state is missing or
wrong, and trims long text. Answer `list` and `lookup` with at most 1 MiB
of JSON.

## Answers and retries

| You answer | GitStack |
| --- | --- |
| `2xx` | Takes the answer. |
| `401` or `403` | Counts the signature as refused: the tracker shows as broken on the settings page, and the links and closes it is owed fail until **Check** passes again. |
| `404` to `link` or `close` | Counts the issue as missing, and doesn't try again. |
| Anything else, or no answer in time | For `list` and `lookup`, shows the tracker as unavailable. For `link` and `close`, tries again. |

A `list` or `lookup` that fails or takes longer than 2 seconds never holds
the Issues tab: its rows are left out, one line says `Linear unavailable`,
and the repo's other trackers list as usual.

A failed `link` or `close` is sent again after 30 seconds, then waiting
twice as long each time, up to an hour between attempts, for 24 hours,
with the same `delivery` each time. A redirect counts as a failure, since
GitStack never follows one.

## Verify the signature

`v1` is the hex HMAC-SHA256 of `<t>.<body>`, keyed with the signing secret,
where `<t>` is the `t` value and `<body>` is the raw request body. It is the
same signature [CI with any builder](/docs/ci-with-any-builder#verify-the-signature)
describes. Check it against the bytes you received before parsing them,
and refuse an old `t`.

## A reference adapter

This adapter keeps its issues in `issues.json`, a JSON array of issues as
above, and answers all four calls. It needs only Go's standard library:

```go
// A GitStack tracker adapter over a JSON file of issues. Run it behind
// HTTPS, with the tracker's signing secret in GITSTACK_SECRET.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Issue struct {
	Key       string `json:"key"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Author    string `json:"author,omitempty"`
	UpdatedAt string `json:"updated_at"`
	URL       string `json:"url,omitempty"`
}

type Request struct {
	Op       string   `json:"op"`
	State    string   `json:"state"`
	Title    string   `json:"title"`
	OnlyKeys bool     `json:"only_keys"`
	Keys     []string `json:"keys"`
	Cursor   string   `json:"cursor"`
	Limit    int      `json:"limit"`
	Key      string   `json:"key"`
}

var (
	secret = os.Getenv("GITSTACK_SECRET")
	file   = "issues.json"
	mu     sync.Mutex
)

func main() {
	http.HandleFunc("POST /gitstack", handle)
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	log.Fatal(http.ListenAndServe(addr, nil))
}

// verify checks X-GitStack-Signature: t=<unix>,v1=<hex HMAC-SHA256 of
// "<t>.<body>">, stamped within five minutes.
func verify(header string, body []byte) bool {
	var t, v1 string
	for _, part := range strings.Split(header, ",") {
		if k, v, ok := strings.Cut(part, "="); ok && k == "t" {
			t = v
		} else if ok && k == "v1" {
			v1 = v
		}
	}
	sec, err := strconv.ParseInt(t, 10, 64)
	if err != nil || time.Since(time.Unix(sec, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(t + "."))
	mac.Write(body)
	return hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(v1))
}

func handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if !verify(r.Header.Get("X-GitStack-Signature"), body) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	log.Printf("%s %s %v", req.Op, req.Key, req.Keys)
	mu.Lock()
	defer mu.Unlock()
	var issues []Issue
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &issues)
	}
	byKey := map[string]*Issue{}
	for i := range issues {
		byKey[issues[i].Key] = &issues[i]
	}
	switch req.Op {
	case "list":
		writeJSON(w, list(issues, req))
	case "lookup":
		found := []Issue{}
		for _, k := range req.Keys {
			if iss, ok := byKey[k]; ok {
				found = append(found, *iss)
			}
		}
		writeJSON(w, map[string]any{"issues": found})
	case "link":
		// A real tracker would attach the stack's link to the issue.
		if byKey[req.Key] == nil {
			http.Error(w, "no such issue", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case "close":
		iss := byKey[req.Key]
		if iss == nil {
			http.Error(w, "no such issue", http.StatusNotFound)
			return
		}
		if iss.State == "open" {
			iss.State, iss.Reason = "closed", "completed"
			iss.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			b, _ := json.MarshalIndent(issues, "", "  ")
			if err := os.WriteFile(file, b, 0o644); err != nil {
				http.Error(w, "could not save", http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unknown op", http.StatusBadRequest)
	}
}

// list is one page, newest update first; the cursor is an offset.
func list(issues []Issue, req Request) map[string]any {
	var match []Issue
	open, closed := 0, 0
	for _, iss := range issues {
		if req.OnlyKeys && !contains(req.Keys, iss.Key) ||
			!strings.Contains(strings.ToLower(iss.Title), strings.ToLower(req.Title)) {
			continue
		}
		if iss.State == "open" {
			open++
		} else {
			closed++
		}
		if req.State == "" || iss.State == req.State {
			match = append(match, iss)
		}
	}
	sort.Slice(match, func(i, j int) bool { return match[i].UpdatedAt > match[j].UpdatedAt })
	at, _ := strconv.Atoi(req.Cursor)
	at = min(at, len(match))
	end := min(at+req.Limit, len(match))
	out := map[string]any{"issues": match[at:end], "counts": map[string]int{"open": open, "closed": closed}}
	if end < len(match) {
		out["next"] = strconv.Itoa(end)
	}
	return out
}

func contains(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
```

Run it with the signing secret, behind a proxy that serves HTTPS:

```sh
GITSTACK_SECRET=<signing secret> go run .
```

To adapt it to a real tracker, replace the file with your tracker's API:
`list` and `lookup` read from it, `link` attaches the stack's link to the
issue, and `close` moves the issue to your tracker's done state.

## Addresses GitStack won't call

GitStack calls adapters under the same rules as webhook builders: the URL
must use HTTPS, and loopback, private, link-local and cloud metadata
addresses are refused, checked after the name resolves, on every call. A
self-hosted server allows private addresses with
`GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE=true`. See
[Addresses GitStack won't deliver to](/docs/ci-with-any-builder#addresses-gitstack-wont-deliver-to).

## A tracker in GitStack itself

A tracker can also be Go code in GitStack, as GitHub's and GitStack's own
are, in `internal/server/connect/<kind>`. It implements
`connect.Tracker` (`internal/server/connect/tracker.go`): its key syntax,
`List`, `Lookup`, `Link` and `Close`, plus `Pages` when GitStack shows its
issues in full and `Creator` when GitStack files them. Run it through the
shared cases in `connect/trackertest`, against a fake of its service, as
`connect/httptracker` does with `httptracker/fakeadapter`, then register
it in the server's `issueTrackers`.
