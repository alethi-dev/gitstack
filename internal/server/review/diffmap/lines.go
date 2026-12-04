package diffmap

// MapLineRange maps an anchor's old-tree (startOld, endOld) line range through
// a sorted list of hunks (output of ParseHunks). Returns the DisplayPosition
// describing where the anchor renders in the new tree.
//
// Git writes an empty side of a hunk as "start,0" where start is the line
// before the gap. A pure insertion "-N,0 +M,K" puts K lines after old line N
// (N is 0 at the top of the file), so line N keeps its place and lines from
// N+1 move down by K. A pure deletion "-N,K +M,0" removes old lines N through
// N+K-1 and leaves the gap after new line M.
//
// Each end of the range is mapped on its own, so a range with lines inserted
// inside it grows to cover them. A range that touches a changed or deleted
// line is outdated, or stale when a deletion removed all of it.
func MapLineRange(hunks []Hunk, startOld, endOld int) DisplayPosition {
	startOffset, endOffset := 0, 0
	for _, h := range hunks {
		if h.OldCount == 0 {
			// Pure insertion after old line h.OldStart.
			if endOld <= h.OldStart {
				break
			}
			if startOld > h.OldStart {
				startOffset += h.NewCount
			}
			endOffset += h.NewCount
			continue
		}

		oldEnd := h.OldStart + h.OldCount - 1 // inclusive
		if endOld < h.OldStart {
			break
		}
		if startOld <= oldEnd {
			// The range touches lines this hunk replaced or removed.
			if h.NewCount == 0 {
				if startOld >= h.OldStart && endOld <= oldEnd {
					return DisplayPosition{Status: StatusStale}
				}
				// Point at the line above the gap, or line 1 when the
				// deletion was at the top of the file.
				line := max(h.NewStart, 1)
				return DisplayPosition{Status: StatusOutdated, StartLine: line, EndLine: line}
			}
			return DisplayPosition{
				Status:    StatusOutdated,
				StartLine: h.NewStart,
				EndLine:   h.NewStart + h.NewCount - 1,
			}
		}
		delta := h.NewCount - h.OldCount
		startOffset += delta
		endOffset += delta
	}
	return DisplayPosition{
		Status:    StatusActive,
		StartLine: startOld + startOffset,
		EndLine:   endOld + endOffset,
	}
}
