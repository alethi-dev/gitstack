package main

import (
	"fmt"
	"regexp"
	"strings"
)

// Body is a changelog entry's markdown body made fit for a Discord embed.
type Body struct {
	// Blocks are the description's paragraphs, lists and code blocks, in
	// order, to be joined by blank lines.
	Blocks []string
	// Images are the body's images, absolute URLs in order. Discord shows
	// them on the card, not in the text.
	Images []string
}

var (
	// imageRe is a markdown image: alt text, then its source.
	imageRe = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	// spacedImageRe is imageRe with the space before it, which goes with
	// an image taken out of a sentence.
	spacedImageRe = regexp.MustCompile(` ?` + imageRe.String())
	// linkRe is the target of a markdown link.
	linkRe    = regexp.MustCompile(`\]\((/[^)\s]*)\)`)
	headingRe = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*\s*$`)
	itemRe    = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+`)
)

// ConvertBody turns an entry's markdown body (the source the /changelog
// page renders) into what a Discord embed shows the same way:
//
//   - The source is wrapped at about 80 columns, and Discord shows every
//     newline, so each paragraph and list item is put back on one line.
//   - Images come out of the text into Images, with site paths made
//     absolute. A video cannot be an embed image, so it becomes a link to
//     the entry, where it plays.
//   - Site-relative links are made absolute.
//   - Headings, which embed descriptions do not render, become bold lines,
//     and tables become code blocks, so their columns still line up.
//
// Code blocks and inline code are kept as they are. entryURL is the
// entry's /changelog URL.
func ConvertBody(src string, site Site, entryURL string) Body {
	var (
		out   Body
		cur   []string // the block being built, one element per output line
		kind  string   // "para", "list", "table" or ""
		fence []string // the code block being read, when inside one
	)
	flush := func() {
		switch kind {
		case "para", "list":
			if b := strings.TrimSpace(strings.Join(cur, "\n")); b != "" {
				out.Blocks = append(out.Blocks, inline(b, site, entryURL, &out))
			}
		case "table":
			out.Blocks = append(out.Blocks, "```\n"+strings.Join(cur, "\n")+"\n```")
		}
		cur, kind = nil, ""
	}
	for _, line := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != nil {
			fence = append(fence, line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				out.Blocks = append(out.Blocks, strings.Join(fence, "\n"))
				fence = nil
			}
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~"):
			flush()
			fence = []string{trimmed}
		case trimmed == "":
			flush()
		case headingRe.MatchString(trimmed):
			flush()
			out.Blocks = append(out.Blocks, "**"+headingRe.FindStringSubmatch(trimmed)[1]+"**")
		case strings.HasPrefix(trimmed, "|"):
			if kind != "table" {
				flush()
				kind = "table"
			}
			cur = append(cur, trimmed)
		case imageRe.FindString(trimmed) == trimmed:
			// An image on a line of its own stands apart from the text
			// around it.
			flush()
			if b := strings.TrimSpace(inline(trimmed, site, entryURL, &out)); b != "" {
				out.Blocks = append(out.Blocks, b)
			}
		case itemRe.MatchString(line):
			if kind != "list" {
				flush()
				kind = "list"
			}
			m := itemRe.FindStringSubmatch(line)
			// Nested items keep an indent Discord reads as nesting.
			indent := ""
			if len(m[1]) >= 2 {
				indent = "  "
			}
			cur = append(cur, indent+m[2]+" "+strings.TrimSpace(line[len(m[0]):]))
		default:
			if kind == "" || kind == "table" {
				flush()
				kind = "para"
			}
			if len(cur) == 0 {
				cur = append(cur, trimmed)
			} else {
				// A wrapped line continues the paragraph or list item.
				cur[len(cur)-1] += " " + trimmed
			}
		}
	}
	if fence != nil {
		out.Blocks = append(out.Blocks, strings.Join(fence, "\n")+"\n```")
	}
	flush()
	return out
}

// inline takes the images out of a block of text (recording them in
// out) and makes its site-relative links absolute, leaving inline code
// alone.
func inline(text string, site Site, entryURL string, out *Body) string {
	parts := strings.Split(text, "`")
	for i := 0; i < len(parts); i += 2 { // even parts are outside code spans
		p := spacedImageRe.ReplaceAllStringFunc(parts[i], func(m string) string {
			src := site.abs(imageRe.FindStringSubmatch(m)[2])
			if isVideo(src) {
				lead := m[:len(m)-len(strings.TrimLeft(m, " "))]
				return fmt.Sprintf("%s[Watch the video](%s)", lead, entryURL)
			}
			out.Images = append(out.Images, src)
			return ""
		})
		parts[i] = linkRe.ReplaceAllStringFunc(p, func(m string) string {
			return "](" + site.abs(linkRe.FindStringSubmatch(m)[1]) + ")"
		})
	}
	return strings.Join(parts, "`")
}

func isVideo(src string) bool {
	path, _, _ := strings.Cut(src, "?")
	path, _, _ = strings.Cut(path, "#")
	path = strings.ToLower(path)
	return strings.HasSuffix(path, ".mp4") || strings.HasSuffix(path, ".webm") || strings.HasSuffix(path, ".mov")
}
