package main

import (
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/alethi-dev/gitstack/changelog"
)

// Discord's limits on a message, counted in UTF-16 code units
// (https://discord.com/developers/docs/resources/message#embed-object-embed-limits).
const (
	maxContent     = 2000
	maxTitle       = 256
	maxDescription = 4096
	// maxEmbeds and maxEmbedChars bound one message: its embeds, and the
	// characters of all its embeds together.
	maxEmbeds     = 10
	maxEmbedChars = 6000
	// maxImages is how many images one card shows: Discord lays out up to
	// four embeds that share a url as one card with an image gallery.
	maxImages = 4
)

// embedColor is the site's brand blue, --color-console-blue (#5aa0ff) in
// ui/styles/theme.css: links, the current item and the primary action.
const embedColor = 0x5aa0ff

// avatarPath is the GitStack mark the hosted site serves
// (marketing/public/assets/brand), square with a transparent background.
const avatarPath = "/assets/brand/gitstack-mark-256.png"

// Payload is the body of a Discord webhook execute request: one message.
type Payload struct {
	Content         string          `json:"content,omitempty"`
	Username        string          `json:"username"`
	AvatarURL       string          `json:"avatar_url"`
	Embeds          []Embed         `json:"embeds"`
	AllowedMentions AllowedMentions `json:"allowed_mentions"`
}

// AllowedMentions with an empty Parse list keeps any @everyone, @here,
// role or user mention in the text from pinging anyone.
type AllowedMentions struct {
	Parse []string `json:"parse"`
}

// Embed is one Discord embed. An entry's card is its first embed; the
// embeds after it that carry only an image and the same URL are the rest
// of the card's gallery.
type Embed struct {
	Title       string `json:"title,omitempty"`
	URL         string `json:"url,omitempty"`
	Description string `json:"description,omitempty"`
	Color       int    `json:"color,omitempty"`
	Image       *Image `json:"image,omitempty"`
}

// Image is an embed's image, by URL.
type Image struct {
	URL string `json:"url"`
}

// chars is what an embed counts toward a message's 6000.
func (e Embed) chars() int { return length(e.Title) + length(e.Description) }

// Site holds the URLs a message links to.
type Site struct {
	// Origin is the public site, https://gitstack.sh.
	Origin string
	// ReleaseRepo is the GitHub repo releases are published to, owner/name.
	ReleaseRepo string
}

func (s Site) changelogURL() string { return s.Origin + "/changelog" }

func (s Site) entryURL(e changelog.Entry) string { return s.changelogURL() + "#" + e.Slug }

func (s Site) githubRelease(version string) string {
	return "https://github.com/" + s.ReleaseRepo + "/releases/tag/v" + version
}

// abs makes a site path absolute; anything else is returned as it is.
func (s Site) abs(link string) string {
	if strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "//") {
		return s.Origin + link
	}
	return link
}

func (s Site) message(content string, embeds []Embed) Payload {
	if embeds == nil {
		embeds = []Embed{}
	}
	return Payload{
		Content:         content,
		Username:        "GitStack",
		AvatarURL:       s.Origin + avatarPath,
		Embeds:          embeds,
		AllowedMentions: AllowedMentions{Parse: []string{}},
	}
}

// ReleaseEntries are the entries that ship in gs version, in the order
// entries lists them (changelog.All: newest first).
func ReleaseEntries(entries []changelog.Entry, version string) []changelog.Entry {
	var out []changelog.Entry
	for _, e := range entries {
		if e.CLI() && e.GSVersion == version {
			out = append(out, e)
		}
	}
	return out
}

// ReleaseMessages are the messages for gs version: a header naming the
// release and how to update, then a card for each entry that ships in it.
// A release with no entries gets the header alone, linked to its GitHub
// release.
func ReleaseMessages(site Site, version string, entries []changelog.Entry) []Payload {
	link := site.changelogURL() + "#gs-" + version
	if len(entries) == 0 {
		link = site.githubRelease(version)
	}
	// The <> around the link keep Discord from adding a preview of it.
	header := fmt.Sprintf("**[gs %s](<%s>) is out.** Update with `gs update`.", version, link)
	return pack(site, header, entries)
}

// DeployMessages are the messages for a deploy that put entries on the
// site: a header, then a card for each entry. None when there are no
// entries.
func DeployMessages(site Site, entries []changelog.Entry) []Payload {
	if len(entries) == 0 {
		return nil
	}
	return pack(site, "**New on gitstack.sh**", entries)
}

// pack puts entries' cards into as few messages as Discord takes, in
// order (highlights, then the rest, then quiet entries), never splitting
// a card. header is the first message's text.
func pack(site Site, header string, entries []changelog.Entry) []Payload {
	var msgs []Payload
	var embeds []Embed
	chars := 0
	for _, e := range ordered(entries) {
		card := Card(site, e)
		n := 0
		for _, em := range card {
			n += em.chars()
		}
		if len(embeds) > 0 && (len(embeds)+len(card) > maxEmbeds || chars+n > maxEmbedChars) {
			msgs = append(msgs, site.message("", embeds))
			embeds, chars = nil, 0
		}
		embeds = append(embeds, card...)
		chars += n
	}
	if len(embeds) > 0 || len(msgs) == 0 {
		msgs = append(msgs, site.message("", embeds))
	}
	msgs[0].Content = header
	return msgs
}

// ordered is entries with highlights first and quiet entries last, each
// group in the order given.
func ordered(entries []changelog.Entry) []changelog.Entry {
	var highlight, rest, quiet []changelog.Entry
	for _, e := range entries {
		switch {
		case e.Highlight:
			highlight = append(highlight, e)
		case e.Quiet:
			quiet = append(quiet, e)
		default:
			rest = append(rest, e)
		}
	}
	return append(append(highlight, rest...), quiet...)
}

// Card is e as Discord embeds: its title linked to its changelog entry,
// its whole body as the description, and its images, the first on the
// card and up to three more in the gallery after it.
func Card(site Site, e changelog.Entry) []Embed {
	url := site.entryURL(e)
	body := ConvertBody(e.Body, site, url)
	blocks := body.Blocks
	if len(blocks) == 0 {
		blocks = []string{e.Summary}
	}
	images := body.Images
	if len(images) > maxImages {
		images = images[:maxImages]
		blocks = append(blocks, fmt.Sprintf("[More screenshots on the changelog](%s)", url))
	}
	if e.Link != "" {
		blocks = append(blocks, fmt.Sprintf("[%s](%s)", e.LinkLabel, site.abs(e.Link)))
	}
	title := e.Title
	if e.Fix {
		title += " (fix)"
	}
	card := []Embed{{
		Title:       clipTitle(title),
		URL:         url,
		Description: fit(blocks, url),
		Color:       embedColor,
	}}
	for i, img := range images {
		if i == 0 {
			card[0].Image = &Image{URL: img}
			continue
		}
		card = append(card, Embed{URL: url, Image: &Image{URL: img}})
	}
	return card
}

// fit joins blocks into a description within Discord's limit. A body too
// long for it is cut at a block boundary and ends with a link to the rest.
func fit(blocks []string, url string) string {
	all := strings.Join(blocks, "\n\n")
	if length(all) <= maxDescription {
		return all
	}
	rest := fmt.Sprintf("[Read the rest on the changelog](%s)", url)
	limit := maxDescription - length(rest) - 2
	var kept []string
	used := 0
	for _, b := range blocks {
		n := length(b)
		if len(kept) > 0 {
			n += 2
		}
		if used+n > limit {
			if len(kept) == 0 {
				kept = append(kept, cutLines(b, limit))
			}
			break
		}
		kept = append(kept, b)
		used += n
	}
	return strings.Join(append(kept, rest), "\n\n")
}

// cutLines cuts one block too long for a description at a line boundary
// within limit, closing a code fence it cuts open.
func cutLines(b string, limit int) string {
	const fence = "\n```"
	var out strings.Builder
	open := false
	for _, line := range strings.Split(b, "\n") {
		if length(out.String())+length(line)+1+len(fence) > limit {
			break
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			open = !open
		}
	}
	if open {
		out.WriteString(fence)
	}
	return out.String()
}

// clipTitle keeps a title within Discord's limit.
func clipTitle(s string) string {
	if length(s) <= maxTitle {
		return s
	}
	r := []rune(s)
	for length(string(r))+3 > maxTitle {
		r = r[:len(r)-1]
	}
	return string(r) + "..."
}

// length counts s as Discord does, in UTF-16 code units.
func length(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
