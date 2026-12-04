package email

import (
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"strings"
	texttemplate "text/template"
	"time"
	"unicode"
)

// Notice is a plain account email: a heading, a few short paragraphs, an
// optional button, and a footer that says why the reader got it. The
// security notices, the address confirm and the billing warnings are all
// Notices (docs/design/2026-11-21-transactional-email.md). Every field is
// plain text: the HTML part escapes it and the text part strips control
// characters, so a value a user chose (a passkey name, a handle) cannot
// inject markup or lines.
type Notice struct {
	To      string
	Subject string
	// Heading is the first line of the body.
	Heading string
	// Paragraphs follow the heading, in order.
	Paragraphs []string
	// ButtonLabel and ButtonURL make the call to action; both or neither.
	// ButtonURL must be absolute (https:// or http://).
	ButtonLabel string
	ButtonURL   string
	// LinkFallback adds the button's URL as a plain link under it, for
	// clients that drop buttons (the invite).
	LinkFallback bool
	// Footer is the small line at the bottom: why the reader got this.
	Footer string
	// Preheader is the hidden line inboxes show after the subject; ""
	// leaves the inbox to show the heading.
	Preheader string
	// BaseURL is the server's public URL, which the logo (LogoPath) and
	// the line under the card link to. "" takes the button URL's origin;
	// with neither the email shows the wordmark alone.
	BaseURL string
}

func (n Notice) validate() error {
	switch {
	case strings.TrimSpace(n.To) == "":
		return fmt.Errorf("email: notice has no recipient")
	case strings.TrimSpace(n.Subject) == "" || strings.TrimSpace(n.Heading) == "":
		return fmt.Errorf("email: notice has no subject or heading")
	case (n.ButtonLabel == "") != (n.ButtonURL == ""):
		return fmt.Errorf("email: notice button needs both a label and a URL")
	case n.ButtonURL != "" && !strings.HasPrefix(n.ButtonURL, "https://") && !strings.HasPrefix(n.ButtonURL, "http://"):
		return fmt.Errorf("email: notice button URL %q is not absolute", n.ButtonURL)
	}
	return nil
}

// plain strips control characters (CR and LF included) from s, so it can
// go into a subject or the text part as one line.
func plain(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
}

// LogoPath is the mark the emails show, on the server's public URL
// (marketing/public/assets/brand; served by every server). Email clients
// do not render SVG, so it is an 80px PNG shown at 40px.
const LogoPath = "/assets/brand/gitstack-mark-80.png"

// Tagline is the line under every email's card, after the site's headline.
const Tagline = "Source control built for agents"

type noticeData struct {
	Heading      string
	Paragraphs   []string
	ButtonLabel  string
	ButtonURL    string
	LinkFallback bool
	Footer       string
	Preheader    string
	BaseURL      string
	Host         string
	LogoURL      string
	DarkCSS      htmltemplate.CSS
}

// origin is the scheme and host of an absolute http(s) URL, "" otherwise.
func origin(raw string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", ""
	}
	return u.Scheme + "://" + u.Host, u.Host
}

// RenderNotice renders n as a Message with both parts.
func RenderNotice(n Notice) (Message, error) {
	if err := n.validate(); err != nil {
		return Message{}, err
	}
	data := noticeData{
		Heading:      plain(n.Heading),
		ButtonLabel:  plain(n.ButtonLabel),
		ButtonURL:    strings.TrimSpace(n.ButtonURL),
		LinkFallback: n.LinkFallback && n.ButtonURL != "",
		Footer:       plain(n.Footer),
		Preheader:    plain(n.Preheader),
		DarkCSS:      htmltemplate.CSS(DarkCSS),
	}
	base := n.BaseURL
	if base == "" {
		base = n.ButtonURL
	}
	if data.BaseURL, data.Host = origin(base); data.BaseURL != "" {
		data.LogoURL = data.BaseURL + LogoPath
	}
	for _, p := range n.Paragraphs {
		if p = plain(p); p != "" {
			data.Paragraphs = append(data.Paragraphs, p)
		}
	}
	var html strings.Builder
	if err := noticeHTML.Execute(&html, data); err != nil {
		return Message{}, fmt.Errorf("email: render notice html: %w", err)
	}
	var text strings.Builder
	if err := noticeText.Execute(&text, data); err != nil {
		return Message{}, fmt.Errorf("email: render notice text: %w", err)
	}
	return Message{
		To:      strings.TrimSpace(n.To),
		Subject: plain(n.Subject),
		HTML:    html.String(),
		Text:    text.String(),
	}, nil
}

// noticeTime is how a notice writes a moment, in loc's 12-hour time with
// the zone's abbreviation: "November 21, 2026 at 9:03 AM EST". A zone with
// no letter abbreviation (Go writes its offset, "+03") is written as an
// offset from UTC ("UTC+3", "UTC+5:30"). A nil loc is UTC.
func noticeTime(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	t = t.In(loc)
	return t.Format("January 2, 2006 at 3:04 PM") + " " + zoneLabel(t)
}

// zoneLabel is t's zone abbreviation, or "UTC±h[:mm]" when the zone has
// none.
func zoneLabel(t time.Time) string {
	name, offset := t.Zone()
	if name != "" && name[0] != '+' && name[0] != '-' {
		return name
	}
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	label := fmt.Sprintf("UTC%s%d", sign, offset/3600)
	if m := offset % 3600 / 60; m != 0 {
		label += fmt.Sprintf(":%02d", m)
	}
	return label
}

// noticeDate is how a notice writes a day: "December 5, 2026".
func noticeDate(t time.Time) string {
	return t.UTC().Format("January 2, 2006")
}

// MaskEmail hides most of an address's local part: "jane@example.com" is
// "j***@example.com". The domain stays, so the owner can still tell which
// address it is.
func MaskEmail(addr string) string {
	local, domain, ok := strings.Cut(strings.TrimSpace(addr), "@")
	if !ok || local == "" {
		return "***"
	}
	first := []rune(local)[0]
	return string(first) + "***@" + domain
}

// The frame every email shares (the invite included): light by default,
// since many clients force or ignore dark styles, with the console's dark
// look for clients that honor prefers-color-scheme (Apple Mail, Outlook
// for Mac). The light colors are inline on every element; the dark ones
// override them by class from the head's media query (DarkCSS).
//
// Email-client constraints: table layout, inline CSS, no web fonts, one
// image (the mark, a PNG by absolute URL with its size set), bgcolor
// beside background-color for clients that drop styles, and a hidden
// preheader.
const inviteFont = `'Inter Tight','Inter',-apple-system,'Segoe UI',Helvetica,Arial,sans-serif`

// The palette. Light: near-white paper, dark ink, the site's blue (a shade
// darker on the button and links, for contrast with white text and on
// white). Dark: the console's paper and ink.
const (
	lightPaper  = "#f4f5f7"
	lightCard   = "#ffffff"
	lightLine   = "#e3e6eb"
	lightInk    = "#0c1118"
	lightBody   = "#3b4350"
	lightMuted  = "#5c6470"
	lightLink   = "#1d4ed8"
	buttonColor = "#2563eb"
)

// DarkCSS is the dark look, which the frame applies under
// @media (prefers-color-scheme: dark).
const DarkCSS = `.gs-paper{background-color:#0c1118 !important}` +
	`.gs-card{background-color:#10161f !important;border-color:#232b3a !important}` +
	`.gs-ink{color:#f2f4f7 !important}` +
	`.gs-body{color:#b6bdc6 !important}` +
	`.gs-muted{color:#8b93a1 !important;border-color:#232b3a !important}` +
	`.gs-link{color:#7dd3fc !important}`

var noticeHTML = htmltemplate.Must(htmltemplate.New("notice.html").Parse(`<!DOCTYPE html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <meta name="color-scheme" content="light dark">
    <meta name="supported-color-schemes" content="light dark">
    <title>{{.Heading}}</title>
    <style>:root{color-scheme:light dark;supported-color-schemes:light dark}@media (prefers-color-scheme: dark){ {{- .DarkCSS -}} }</style>
  </head>
  <body class="gs-paper" style="margin:0;padding:0;background-color:` + lightPaper + `;" bgcolor="` + lightPaper + `">
    {{- if .Preheader}}
    <div style="display:none;max-height:0;max-width:0;opacity:0;overflow:hidden;">{{.Preheader}}</div>
    {{- end}}
    <table role="presentation" class="gs-paper" width="100%" cellpadding="0" cellspacing="0" border="0" bgcolor="` + lightPaper + `" style="background-color:` + lightPaper + `;">
      <tr>
        <td align="center" style="padding:40px 16px 48px;">
          <table role="presentation" width="560" cellpadding="0" cellspacing="0" border="0" style="width:560px;max-width:100%;">
            <tr>
              <td style="padding:0 4px 20px;">
                <table role="presentation" cellpadding="0" cellspacing="0" border="0">
                  <tr>
                    {{- if .LogoURL}}
                    <td valign="middle" style="padding-right:10px;"><img src="{{.LogoURL}}" width="40" height="40" alt="GitStack" style="display:block;width:40px;height:40px;border:0;outline:none;"></td>
                    {{- end}}
                    <td valign="middle" class="gs-ink" style="font-family:` + inviteFont + `;font-size:18px;font-weight:600;letter-spacing:-0.02em;color:` + lightInk + `;">GitStack</td>
                  </tr>
                </table>
              </td>
            </tr>
            <tr>
              <td class="gs-card" bgcolor="` + lightCard + `" style="background-color:` + lightCard + `;border:1px solid ` + lightLine + `;border-radius:12px;padding:36px 32px;">
                <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">
                  <tr>
                    <td class="gs-ink" style="font-family:` + inviteFont + `;font-size:22px;line-height:1.35;font-weight:600;letter-spacing:-0.02em;color:` + lightInk + `;padding-bottom:14px;">{{.Heading}}</td>
                  </tr>
                  {{- range .Paragraphs}}
                  <tr>
                    <td class="gs-body" style="font-family:` + inviteFont + `;font-size:15px;line-height:1.6;color:` + lightBody + `;padding-bottom:16px;">{{.}}</td>
                  </tr>
                  {{- end}}
                  {{- if .ButtonURL}}
                  <tr>
                    <td align="left" style="padding:8px 0 16px;">
                      <table role="presentation" cellpadding="0" cellspacing="0" border="0">
                        <tr>
                          <td align="center" bgcolor="` + buttonColor + `" style="background-color:` + buttonColor + `;border-radius:8px;">
                            <a href="{{.ButtonURL}}" style="display:inline-block;padding:12px 28px;font-family:` + inviteFont + `;font-size:15px;font-weight:600;color:#ffffff;text-decoration:none;border-radius:8px;">{{.ButtonLabel}}</a>
                          </td>
                        </tr>
                      </table>
                    </td>
                  </tr>
                  {{- end}}
                  {{- if .LinkFallback}}
                  <tr>
                    <td class="gs-muted" style="font-family:` + inviteFont + `;font-size:13px;line-height:1.6;color:` + lightMuted + `;padding-bottom:16px;">Or paste this link into your browser:<br><a class="gs-link" href="{{.ButtonURL}}" style="color:` + lightLink + `;text-decoration:underline;word-break:break-all;">{{.ButtonURL}}</a></td>
                  </tr>
                  {{- end}}
                  {{- if .Footer}}
                  <tr>
                    <td class="gs-muted" style="border-top:1px solid ` + lightLine + `;font-family:` + inviteFont + `;font-size:13px;line-height:1.6;color:` + lightMuted + `;padding-top:20px;">{{.Footer}}</td>
                  </tr>
                  {{- end}}
                </table>
              </td>
            </tr>
            <tr>
              <td align="center" class="gs-muted" style="padding-top:24px;font-family:` + inviteFont + `;font-size:12px;line-height:1.6;color:` + lightMuted + `;">GitStack &middot; ` + Tagline + `{{if .BaseURL}} &middot; <a class="gs-link" href="{{.BaseURL}}" style="color:` + lightLink + `;text-decoration:underline;">{{.Host}}</a>{{end}}</td>
            </tr>
          </table>
        </td>
      </tr>
    </table>
  </body>
</html>
`))

var noticeText = texttemplate.Must(texttemplate.New("notice.txt").Parse(`{{.Heading}}
{{range .Paragraphs}}
{{.}}
{{end}}
{{- if .ButtonURL}}
{{.ButtonLabel}}:
{{.ButtonURL}}
{{end}}
{{- if .Footer}}
{{.Footer}}
{{end}}
GitStack - ` + Tagline + `
{{- if .BaseURL}}
{{.BaseURL}}
{{- end}}
`))
