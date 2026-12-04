package server

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

func intPtr(i int) *int { return &i }

// parseHunksInto fills fd.Hunks from `git diff --unified=N` output for a
// single file. Status / old-path are resolved upstream from --name-status,
// so this only parses @@ hunks, line bodies, and the binary marker. On a
// "Binary files … differ" line it sets fd.Binary and clears Hunks.
func parseHunksInto(fd *FileDiff, out []byte) error {
	fd.Hunks = []DiffHunk{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var cur *DiffHunk
	var oldLine, newLine int
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "Binary files "):
			fd.Binary = true
			fd.Hunks = nil
			return nil
		case strings.HasPrefix(line, "@@"):
			h, ostart, nstart, err := parseHunkHeader(line)
			if err != nil {
				return err
			}
			fd.Hunks = append(fd.Hunks, h)
			cur = &fd.Hunks[len(fd.Hunks)-1]
			oldLine, newLine = ostart, nstart
		case strings.HasPrefix(line, "diff "),
			strings.HasPrefix(line, "index "),
			strings.HasPrefix(line, "--- "),
			strings.HasPrefix(line, "+++ "),
			strings.HasPrefix(line, "new file mode"),
			strings.HasPrefix(line, "deleted file mode"),
			strings.HasPrefix(line, "old mode"),
			strings.HasPrefix(line, "new mode"),
			strings.HasPrefix(line, "rename "),
			strings.HasPrefix(line, "copy "),
			strings.HasPrefix(line, "similarity "),
			strings.HasPrefix(line, "dissimilarity "):
			// file-level metadata, skip
		default:
			if cur == nil {
				continue
			}
			if line == "" {
				continue
			}
			switch line[0] {
			case ' ':
				cur.Lines = append(cur.Lines, DiffLine{Kind: "context", Content: line[1:], OldNum: intPtr(oldLine), NewNum: intPtr(newLine)})
				oldLine++
				newLine++
			case '+':
				cur.Lines = append(cur.Lines, DiffLine{Kind: "add", Content: line[1:], OldNum: nil, NewNum: intPtr(newLine)})
				newLine++
			case '-':
				cur.Lines = append(cur.Lines, DiffLine{Kind: "del", Content: line[1:], OldNum: intPtr(oldLine), NewNum: nil})
				oldLine++
			case '\\':
				// "\ No newline at end of file" — not a content row
			}
		}
	}
	return sc.Err()
}

// parseHunkHeader parses "@@ -a,b +c,d @@ optional-section-heading".
func parseHunkHeader(line string) (DiffHunk, int, int, error) {
	end := strings.Index(line[2:], "@@")
	if end < 0 {
		return DiffHunk{}, 0, 0, fmt.Errorf("bad hunk header: %s", line)
	}
	body := strings.TrimSpace(line[2 : 2+end])
	parts := strings.Fields(body)
	if len(parts) < 2 {
		return DiffHunk{}, 0, 0, fmt.Errorf("bad hunk header: %s", line)
	}
	oStart, oLines := splitNumPair(strings.TrimPrefix(parts[0], "-"))
	nStart, nLines := splitNumPair(strings.TrimPrefix(parts[1], "+"))
	return DiffHunk{OldStart: oStart, OldLines: oLines, NewStart: nStart, NewLines: nLines, Lines: []DiffLine{}}, oStart, nStart, nil
}

func splitNumPair(s string) (start, count int) {
	parts := strings.SplitN(s, ",", 2)
	start, _ = strconv.Atoi(parts[0])
	count = 1
	if len(parts) == 2 {
		count, _ = strconv.Atoi(parts[1])
	}
	return start, count
}
