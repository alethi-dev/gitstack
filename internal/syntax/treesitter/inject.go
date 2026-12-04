package treesitter

import (
	"bytes"
	"strings"
)

// injectPrefix marks a capture whose text belongs to another bundled grammar:
// "inject.<form>". A grammar that keeps embedded code as one opaque node (gsx
// keeps Go function bodies and { } expressions as plain text) captures that
// node under this prefix, and highlight re-reads it with the other grammar.
// The capture itself never renders.
const injectPrefix = "inject."

// injectForm is how one kind of embedded region is made into a whole source
// file for its grammar: the region's text goes between prefix and suffix, so
// a function body parses as a function body rather than as stray statements.
type injectForm struct {
	lang           string
	prefix, suffix string
}

// injectForms maps the part of an "inject.<form>" capture name after the
// prefix to how its regions are parsed.
var injectForms = map[string]injectForm{
	"go.body": {lang: "go", prefix: "func _() {\n", suffix: "\n}\n"},
	"go.expr": {lang: "go", prefix: "var _ = ", suffix: "\n"},
}

// injectRegion is one embedded region placed in a combined source: its bytes
// sit at [at, at+end-start) there and at [start, end) in the host source.
type injectRegion struct {
	start, end uint32
	at         uint32
}

// inject replaces every inject.* capture in raw with the captures the target
// grammar finds in that region. All regions for one grammar are parsed as one
// combined source (one parse per grammar, however many regions), each wrapped
// by its form, and the captures are shifted back onto the host's bytes. A
// capture that crosses a region's edge (a wrapper token) is dropped. Injected
// captures rank after the host's on equal-width ties. A grammar that fails to
// parse leaves its regions unclassed rather than failing the render.
func inject(raw []rawCapture, src []byte) []rawCapture {
	var (
		host     = raw[:0:0]
		combined = map[string]*bytes.Buffer{}
		regions  = map[string][]injectRegion{}
		seen     = map[[2]uint32]bool{}
	)
	for _, r := range raw {
		name, isInject := strings.CutPrefix(r.capture, injectPrefix)
		form, ok := injectForms[name]
		if !isInject || !ok {
			host = append(host, r)
			continue
		}
		if seen[[2]uint32{r.start, r.end}] || int(r.end) > len(src) {
			continue
		}
		seen[[2]uint32{r.start, r.end}] = true
		buf := combined[form.lang]
		if buf == nil {
			buf = &bytes.Buffer{}
			if form.lang == "go" {
				buf.WriteString("package p\n")
			}
			combined[form.lang] = buf
		}
		buf.WriteString(form.prefix)
		regions[form.lang] = append(regions[form.lang], injectRegion{start: r.start, end: r.end, at: uint32(buf.Len())})
		buf.Write(src[r.start:r.end])
		buf.WriteString(form.suffix)
	}
	if len(regions) == 0 {
		return raw
	}
	out := host
	order := len(raw)
	for lang, regs := range regions {
		b, ok := registry[lang]
		if !ok {
			continue
		}
		caps, err := captures(lang, combined[lang].Bytes(), b.query)
		if err != nil {
			continue
		}
		for _, c := range caps {
			reg, ok := regionFor(regs, c.start)
			if !ok || c.end > reg.at+(reg.end-reg.start) {
				continue
			}
			shift := reg.start - reg.at
			out = append(out, rawCapture{
				start:   c.start + shift,
				end:     c.end + shift,
				capture: c.capture,
				order:   order + c.order,
			})
		}
		order += len(caps)
	}
	return out
}

// regionFor returns the region whose combined-source range holds offset. regs
// are in ascending at order, as inject builds them.
func regionFor(regs []injectRegion, offset uint32) (injectRegion, bool) {
	lo, hi := 0, len(regs)
	for lo < hi {
		mid := (lo + hi) / 2
		if regs[mid].at+(regs[mid].end-regs[mid].start) <= offset {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(regs) && regs[lo].at <= offset {
		return regs[lo], true
	}
	return injectRegion{}, false
}
