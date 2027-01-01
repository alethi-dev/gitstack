package views

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// The review header, top to bottom: the stack ribbon (the stack's name,
// one segment per review, the position), the status chip beside the
// title, the meta row (author, age, size) and the review's description.

// reviewRibbonSeg is one review of the stack in the header's ribbon.
type reviewRibbonSeg struct {
	ReviewID string
	Href     string
	// State is the segment's look: "ok" (approved), "need" (needs an
	// LGTM), "open" (needs none and has none), "landed", "abandoned", or
	// "uncovered" (the uncovered page's own segment).
	State   string
	Label   string
	Current bool
}

// reviewRibbonSegs lists the stack's reviews bottom to top, the way the
// ribbon draws them (oldest left), and on the uncovered page the
// uncovered commits after them as the current segment. A viewed review
// the stack no longer lists (an abandoned one leaves the manifest) keeps
// its segment at its last position.
func reviewRibbonSegs(data ReviewPageData) []reviewRibbonSeg {
	segs := make([]reviewRibbonSeg, 0, len(data.StackRows)+1)
	seg := func(row OpenReviewRow) reviewRibbonSeg {
		state := reviewRibbonState(row)
		label := row.ReviewID
		if row.Title != "" {
			label += " " + row.Title
		}
		return reviewRibbonSeg{
			ReviewID: row.ReviewID,
			Href:     reviewStackHref(data, row),
			State:    state,
			Label:    label + ", " + reviewRibbonStateWords(state),
			Current:  !data.IsUncovered && row.ReviewID == data.ReviewID,
		}
	}
	listed := false
	for _, row := range data.StackRows {
		segs = append(segs, seg(row))
		listed = listed || row.ReviewID == data.ReviewID
	}
	if !listed && !data.IsUncovered && data.ReviewID != "" && len(segs) > 0 {
		at := min(max(data.PositionInStack-1, 0), len(segs))
		self := seg(OpenReviewRow{ReviewID: data.ReviewID, Title: data.Title, Status: data.Status})
		segs = append(segs[:at], append([]reviewRibbonSeg{self}, segs[at:]...)...)
	}
	if data.IsUncovered {
		segs = append(segs, reviewRibbonSeg{
			Href:    reviewUncoveredHref(data),
			State:   "uncovered",
			Label:   "Uncovered, " + pluralCommits(data.Uncovered.CommitCount),
			Current: true,
		})
	}
	return segs
}

// stackRibbonOf is an open stack's ribbon as the /stacks evaluation reads
// it (RepoHomeReview), bottom to top, with no review current: approved
// where a review shows as LGTM'd, needing an LGTM where the policy still
// wants one.
func stackRibbonOf(g RepoHomeBranchGroup) []reviewRibbonSeg {
	segs := make([]reviewRibbonSeg, 0, len(g.Reviews))
	for _, r := range g.Reviews {
		state := reviewRibbonState(OpenReviewRow{Status: r.Status, Approved: reviewHasLGTM(r), NeedsLGTM: !r.HasLGTM})
		label := r.ReviewID
		if r.Title != "" {
			label += " " + r.Title
		}
		segs = append(segs, reviewRibbonSeg{ReviewID: r.ReviewID, Href: r.URL, State: state, Label: label + ", " + reviewRibbonStateWords(state)})
	}
	return segs
}

func reviewRibbonState(row OpenReviewRow) string {
	switch {
	case row.Status == "landed":
		return "landed"
	case row.Status == "abandoned":
		return "abandoned"
	case row.Approved:
		return "ok"
	case row.NeedsLGTM:
		return "need"
	default:
		return "open"
	}
}

func reviewRibbonStateWords(state string) string {
	switch state {
	case "ok":
		return "approved"
	case "need":
		return "needs an LGTM"
	default:
		return state
	}
}

func reviewRibbonSegClass(seg reviewRibbonSeg) string {
	if seg.Current {
		return "is-" + seg.State + " is-current"
	}
	return "is-" + seg.State
}

// reviewRibbonSegsStyle hands the segment count to the ribbon's CSS, which
// sizes the row from it: segments shrink to fit, and when even the
// narrowest do not, the row leaves them out.
func reviewRibbonSegsStyle(n int) templ.Attributes {
	return templ.Attributes{"style": "--n:" + strconv.Itoa(n)}
}

// reviewRibbonPos is the viewed review's place in the stack: N of Of,
// bottom first.
type reviewRibbonPos struct{ N, Of int }

// reviewRibbonPosition is the viewed review's place in the stack, or zero
// off the stack (the uncovered page).
func reviewRibbonPosition(data ReviewPageData) reviewRibbonPos {
	if data.IsUncovered {
		return reviewRibbonPos{}
	}
	segs := reviewRibbonSegs(data)
	for i, seg := range segs {
		if seg.Current {
			return reviewRibbonPos{N: i + 1, Of: len(segs)}
		}
	}
	return reviewRibbonPos{}
}

// reviewChipWords is the word the chip shows for each state. The island's
// copy is ui/widgets/action-panel/headerChip.ts CHIP_WORDS.
var reviewChipWords = map[string]string{
	"ready":       "Approved",
	"need":        "Needs LGTM",
	"cla":         "Needs CLA",
	"approval":    "Needs approval",
	"syncing":     "Syncing",
	"running":     "CI running",
	"failing":     "CI failing",
	"errored":     "Checks errored",
	"broken":      "Policy broken",
	"provisional": "Waiting on checks",
	"rebase":      "Needs rebase",
	"blocked":     "Blocked",
	"landed":      "Landed",
	"reverted":    "Reverted",
	"abandoned":   "Abandoned",
	"neutral":     "No checks",
	"uncovered":   "Not in a review",
}

// reviewChipState is the chip's state: the uncovered page's own, the
// bar's (ReviewPageData.Chip), or for a review the server drew none for
// (one not pushed yet) its status.
func reviewChipState(data ReviewPageData) string {
	switch {
	case data.IsUncovered:
		return "uncovered"
	case data.Chip != "":
		return data.Chip
	case data.Status == "landed", data.Status == "abandoned":
		return data.Status
	}
	return "neutral"
}

// reviewChipLabel is the chip's text: the state's word, or on the
// uncovered page the commits' count.
func reviewChipLabel(data ReviewPageData) string {
	if data.IsUncovered {
		return pluralCommits(data.Uncovered.CommitCount)
	}
	if data.ChipWord != "" && data.Chip != "" {
		return data.ChipWord
	}
	return reviewChipWords[reviewChipState(data)]
}

func reviewChipAria(data ReviewPageData) string {
	if data.IsUncovered {
		return reviewChipLabel(data) + ", " + reviewChipWords["uncovered"]
	}
	return data.ReviewID + ", " + reviewChipLabel(data)
}

// reviewMetaAge is the meta row's age: when the viewed patchset was pushed,
// short ("11m", "3d", "Sep 29").
func reviewMetaAge(data ReviewPageData) string {
	return strings.TrimSuffix(data.PatchsetAge, " ago")
}

// reviewLandedTogether words the other reviews a landed review landed
// with: "with the 3 reviews below it" when they all sat below it in the
// stack, else "with 3 other reviews"; "" when it landed alone.
func reviewLandedTogether(data ReviewPageData, l ReviewLanded) string {
	n := len(l.Together)
	if n == 0 {
		return ""
	}
	pos := map[string]int{}
	for i, row := range data.StackRows {
		pos[row.ReviewID] = i
	}
	self, known := pos[data.ReviewID]
	below := known
	for _, p := range l.Together {
		if i, ok := pos[p.ReviewID]; !ok || i > self {
			below = false
		}
	}
	switch {
	case below && n == 1:
		return "with the review below it"
	case below:
		return "with the " + strconv.Itoa(n) + " reviews below it"
	case n == 1:
		return "with 1 other review"
	}
	return "with " + strconv.Itoa(n) + " other reviews"
}

// ReviewAbandoned says when an abandoned review was abandoned and why.
type ReviewAbandoned struct {
	// When is the time ("Oct 3 11:56" UTC); history.js rewrites it in the
	// viewer's zone from At (RFC3339). Both are "" when unrecorded.
	When      string
	WhenTitle string
	At        string
	// Reason is what gs review abandon --reason recorded, "" for none.
	Reason string
}

// reviewHasNotices reports whether the header has a notice row to show.
func reviewHasNotices(data ReviewPageData) bool {
	return (data.CLA != nil && (data.CLA.CanAgree || !data.CLA.Agreed)) || data.Blocked ||
		data.Vouch != nil || data.VouchSelf != nil || data.Landed != nil ||
		data.Abandoned != nil || data.Rewritten != nil || reviewBehindLatest(data) || data.IsPRSynced
}

// reviewAgeWords is a push age split for a notice: the part set in bold
// and what follows ("4m", " ago"), or plain words ("just now").
type reviewAgeWords struct{ Em, After, Plain string }

// reviewNewerPatchsetAge words when the newest patchset was pushed.
func reviewNewerPatchsetAge(data ReviewPageData) reviewAgeWords {
	for _, row := range data.Patchsets {
		if row.Num != data.LatestPatchsetNum || row.Age == "" {
			continue
		}
		switch {
		case row.Age == "just now":
			return reviewAgeWords{Plain: "just now"}
		case strings.HasSuffix(row.Age, " ago"):
			return reviewAgeWords{Em: strings.TrimSuffix(row.Age, " ago"), After: " ago"}
		default:
			return reviewAgeWords{Em: row.Age}
		}
	}
	return reviewAgeWords{}
}

// reviewersEditable reports whether the meta row offers the reviewer
// picker: the viewer may change the reviewers of a review with patches.
func reviewersEditable(data ReviewPageData) bool {
	return data.ReviewersEdit != nil && !data.IsUncovered && !data.NoPatchsets
}

// reviewMetaEntries are the people the meta row's Reviewers item lists:
// the requested reviewers, then whoever approved without being asked.
func reviewMetaEntries(data ReviewPageData) []ReviewerEntry {
	if data.IsUncovered || data.NoPatchsets {
		return nil
	}
	return data.ReviewerEntries
}

// reviewMetaNamed is how many people the meta row names with their handle:
// all of them up to three; past that it shows avatars only, so the item
// keeps its width from four reviewers to forty.
const reviewMetaNamed = 3

// reviewMetaAvatars is how many avatars the meta row draws before "+N".
const reviewMetaAvatars = 6

// reviewMetaShown are the entries the meta row draws, and how many more
// "+N" stands for.
func reviewMetaShown(entries []ReviewerEntry) ([]ReviewerEntry, int) {
	if len(entries) <= reviewMetaAvatars {
		return entries, 0
	}
	return entries[:reviewMetaAvatars], len(entries) - reviewMetaAvatars
}

// reviewerSummary is a person's name and state in one line, for a hover
// title or an accessible name: "dana, approved, LGTM on patch 3".
func reviewerSummary(e ReviewerEntry) string {
	out := reviewIdentityLabel(e.Person) + ", " + e.Word
	if e.Detail != "" {
		out += ", " + e.Detail
	}
	return out
}

// reviewerSummaries joins reviewerSummary for the people "+N" hides.
func reviewerSummaries(entries []ReviewerEntry) string {
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = reviewerSummary(e)
	}
	return strings.Join(parts, "; ")
}

// reviewerOptionLabel is a picker row's accessible name: handle, display
// name when it differs, state word and its detail.
func reviewerOptionLabel(e ReviewerEntry) string {
	label := reviewIdentityLabel(e.Person)
	if e.Person.Name != "" && e.Person.Name != label {
		label += ", " + e.Person.Name
	}
	label += ", " + e.Word
	if e.Detail != "" {
		label += ", " + e.Detail
	}
	return label
}

// reviewerOptionID is a picker row's element id, for
// aria-activedescendant: the reviewer key with anything but letters and
// digits made a dash, as the script makes it (optionID).
func reviewerOptionID(e ReviewerEntry) string {
	b := []byte(e.Key)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			b[i] = '-'
		}
	}
	return "rv-rp-opt-" + string(b)
}

// reviewerSubline is what a picker row shows after the name: a person's
// display name when it says more, or a group's size.
func reviewerSubline(e ReviewerEntry) string {
	if e.Group {
		if e.GroupSize == 1 {
			return "1 person"
		}
		if e.GroupSize > 0 {
			return itoa(e.GroupSize) + " people"
		}
		return ""
	}
	return reviewerDisplayName(e.Person)
}

// reviewerPickerRequested is the picker's Requested section: the
// requested entries, then who the stack's list names and this review
// leaves out ("not here", unchecked).
func reviewerPickerRequested(entries []ReviewerEntry, e *ReviewersEdit) []ReviewerEntry {
	out := reviewerEntriesWhere(entries, true)
	if e != nil {
		out = append(out, e.NotHere...)
	}
	return out
}

// reviewerRequestedCount is how many of entries are requested.
func reviewerRequestedCount(entries []ReviewerEntry) int {
	n := 0
	for _, e := range entries {
		if e.Requested {
			n++
		}
	}
	return n
}

// reviewerEntriesWhere filters entries by whether they were requested.
func reviewerEntriesWhere(entries []ReviewerEntry, requested bool) []ReviewerEntry {
	var out []ReviewerEntry
	for _, e := range entries {
		if e.Requested == requested && e.Key != "" {
			out = append(out, e)
		}
	}
	return out
}

// reviewersNeedsJSON is the policy's unmet requirements for the
// picker's script, which offers the groups they name.
func reviewersNeedsJSON(edit *ReviewersEdit) string {
	if edit == nil || len(edit.Needs) == 0 {
		return "[]"
	}
	b, err := json.Marshal(edit.Needs)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// reviewIdentityLabel names a person as the status popover does
// (widgets/action-panel/people.ts): their handle, else their name, else
// their ULID cut short.
func reviewIdentityLabel(p ReviewIdentityRow) string {
	switch {
	case p.Handle != "":
		return p.Handle
	case p.Name != "":
		return p.Name
	case len(p.ULID) > 9:
		return p.ULID[:9] + "..."
	}
	return p.ULID
}

// reviewerDisplayName is a person's display name when it says more than
// the label the row already shows, else "".
func reviewerDisplayName(p ReviewIdentityRow) string {
	if p.Name == reviewIdentityLabel(p) {
		return ""
	}
	return p.Name
}
