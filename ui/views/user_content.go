package views

import "github.com/a-h/templ"

// userContentAttrs goes on every element that holds HTML rendered from what
// a person wrote or a repo holds: a README, an issue and its comments, a
// review or stack description, a repo's CLA. That HTML is sanitized, but it
// keeps links, same-site ones included, and the console body has
// hx-boost="true", so a click on such a link would be an htmx request whose
// answer is swapped into the page. hx-disable stops htmx processing anything
// inside, so its links are ordinary navigations and no htmx attribute in it
// ever runs (the sanitizer drops those anyway); hx-boost="false" says the
// same for the boost alone.
func userContentAttrs() templ.Attributes {
	return templ.Attributes{"hx-boost": "false", "hx-disable": true}
}
