package httpapi

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

// xmlAttrNamespace is the namespace the decoder gives xml:space, xml:lang
// and the other reserved xml: attributes.
const xmlAttrNamespace = "http://www.w3.org/XML/1998/namespace"

// xlinkNamespace holds the old link attributes (xlink:href, xlink:title,
// xlink:show, ...). On an <a> they are all part of the link.
const xlinkNamespace = "http://www.w3.org/1999/xlink"

// svgLinkAttrs are the unprefixed <a> attributes that only describe the
// link. Everything else on an <a> (transform, fill, class, style, id, ...)
// styles or positions its children, so the rewrite keeps it.
var svgLinkAttrs = map[string]bool{
	"href": true, "target": true, "rel": true, "download": true, "ping": true,
	"hreflang": true, "type": true, "referrerpolicy": true,
}

// svgTextElements are the elements whose children are text content. An <a>
// inside one acts like a <tspan>, and a <g> there would not render.
var svgTextElements = map[string]bool{"text": true, "tspan": true, "textpath": true}

// stripSVGLinks turns every SVG <a> element into the plain group it draws
// as: <g>, or <tspan> inside text, with the link attributes dropped and
// the other attributes and every child kept. Diagram tools put links on
// nodes, and an SVG shown as an image cannot follow them anyway, so this
// lets those files render instead of failing looksSafeInlineSVG. Only the
// <a> start and end tags are rewritten; every other byte is copied as it
// was, and the caller still runs the result through looksSafeInlineSVG.
//
// It returns body itself when there is no <a>, and ok=false when it cannot
// rewrite safely: the markup does not parse, or an <a> carries a namespace
// declaration (its children may depend on it) or a namespaced attribute
// that is not an xlink or xml: one (rewriting it would need the prefix,
// which the decoder does not keep).
func stripSVGLinks(body []byte) (out []byte, ok bool) {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = true
	d.Entity = xml.HTMLEntity
	type edit struct {
		start, end int64
		text       string
	}
	type open struct {
		anchor bool
		tag    string // replacement element name, for an anchor
		inText bool
	}
	var edits []edit
	var stack []open
	for {
		before := d.InputOffset()
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			inText := len(stack) > 0 && stack[len(stack)-1].inText
			if t.Name.Space != svgNamespace || t.Name.Local != "a" {
				stack = append(stack, open{inText: inText || svgTextElements[strings.ToLower(t.Name.Local)]})
				continue
			}
			tag := "g"
			if inText {
				tag = "tspan"
			}
			start, ok := svgGroupStartTag(tag, t.Attr)
			if !ok {
				return nil, false
			}
			edits = append(edits, edit{before, d.InputOffset(), start})
			stack = append(stack, open{anchor: true, tag: tag, inText: inText})
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, false
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top.anchor {
				// A self-closing <a/> has an empty end range here, so
				// this inserts the closing tag right after the start tag.
				edits = append(edits, edit{before, d.InputOffset(), "</" + top.tag + ">"})
			}
		}
	}
	if len(edits) == 0 {
		return body, true
	}
	var b bytes.Buffer
	b.Grow(len(body))
	var at int64
	for _, e := range edits {
		b.Write(body[at:e.start])
		b.WriteString(e.text)
		at = e.end
	}
	b.Write(body[at:])
	return b.Bytes(), true
}

// svgGroupStartTag writes the start tag that replaces an <a>: the element
// named tag with the anchor's non-link attributes. ok is false when an
// attribute cannot be carried over as it was (see stripSVGLinks).
func svgGroupStartTag(tag string, attrs []xml.Attr) (string, bool) {
	var b strings.Builder
	b.WriteString("<" + tag)
	for _, a := range attrs {
		switch {
		case a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns"):
			return "", false
		case a.Name.Space == xlinkNamespace:
			continue
		case a.Name.Space != "" && a.Name.Space != xmlAttrNamespace:
			return "", false
		case a.Name.Space == "" && svgLinkAttrs[strings.ToLower(a.Name.Local)]:
			continue
		}
		name := a.Name.Local
		if a.Name.Space == xmlAttrNamespace {
			name = "xml:" + name
		}
		b.WriteString(" " + name + `="`)
		if err := xml.EscapeText(&b, []byte(a.Value)); err != nil {
			return "", false
		}
		b.WriteString(`"`)
	}
	b.WriteString(">")
	return b.String(), true
}
